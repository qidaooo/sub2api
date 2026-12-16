package codexeval

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type fingerprintReply struct {
	Text    string
	numbers []int
	minimum int
}

func (r fingerprintReply) Count() int { return len(r.numbers) }

func (r fingerprintReply) Valid() bool { return r.Count() > 0 && r.Count() >= r.minimum }

type fingerprintDiagnostic struct {
	Index   int  `json:"index"`
	Parsed  int  `json:"parsed_numbers"`
	Minimum int  `json:"minimum_numbers"`
	Valid   bool `json:"accepted"`
}

type fingerprintSequence struct {
	Autocorrelation float64 `json:"autocorrelation"`
	SmallStepShare  float64 `json:"small_step_share"`
	ModelLike       bool    `json:"model_like"`
}

type fingerprintCandidate struct {
	Model       string   `json:"model"`
	DisplayName string   `json:"display_name"`
	Family      string   `json:"family"`
	FamilyName  string   `json:"family_name"`
	Probability *float64 `json:"probability"`
	Score       float64  `json:"score"`
}

type fingerprintAttribution struct {
	Decision         string                  `json:"decision,omitempty"`
	Prediction       string                  `json:"prediction"`
	PredictionName   string                  `json:"prediction_name,omitempty"`
	Probability      *float64                `json:"probability"`
	Used             int                     `json:"used_outputs"`
	FamilyPrediction string                  `json:"family_prediction_name"`
	Sequence         *fingerprintSequence    `json:"sequence,omitempty"`
	Results          []fingerprintCandidate  `json:"results"`
	Diagnostics      []fingerprintDiagnostic `json:"diagnostics"`
}

const maxValue = 355

var digitRuns = regexp.MustCompile(`[0-9]+`)

// parseNumbers keeps the longest run of in-range integers. Letters split runs.
func parseNumbers(text string) []int {
	var best, current []int
	end := 0
	for _, span := range digitRuns.FindAllStringIndex(text, -1) {
		if strings.ContainsFunc(text[end:span[0]], unicode.IsLetter) {
			if len(current) > len(best) {
				best = current
			}
			current = nil
		}
		if n, err := strconv.Atoi(text[span[0]:span[1]]); err == nil && n >= 1 && n <= maxValue {
			current = append(current, n)
		}
		end = span[1]
	}
	if len(current) > len(best) {
		best = current
	}
	return best
}

func prepareFingerprint(text string, expected int) fingerprintReply {
	numbers := parseNumbers(text)
	if len(numbers) > expected {
		numbers = numbers[:expected]
		values := make([]string, len(numbers))
		for i, n := range numbers {
			values[i] = strconv.Itoa(n)
		}
		text = strings.Join(values, ", ")
	}
	minimum := max(80, int(math.Ceil(float64(expected)*0.55)))
	return fingerprintReply{Text: text, numbers: numbers, minimum: minimum}
}

// analyzeFingerprint returns nil when none of the replies contains enough valid numbers.
func analyzeFingerprint(replies []fingerprintReply) *fingerprintAttribution {
	d := &sharedDetector
	r := &fingerprintAttribution{}
	var accepted [][]int
	for i, reply := range replies {
		valid := reply.Valid()
		r.Diagnostics = append(r.Diagnostics, fingerprintDiagnostic{i, reply.Count(), reply.minimum, valid})
		if valid {
			accepted = append(accepted, reply.numbers)
		}
	}
	r.Used = len(accepted)
	if r.Used == 0 {
		return nil
	}
	r.Sequence = sequenceShape(accepted)
	if !r.Sequence.ModelLike {
		r.Decision = "not_model"
		r.PredictionName = "Not a model reply"
		return r
	}
	ranking := d.rank(accepted)
	var probabilities []float64
	if r.Used == fingerprintChallengeCount {
		probabilities = softmax(ranking, d.Calibration.Tau)
	} else {
		r.Decision = "partial"
	}
	r.Results = make([]fingerprintCandidate, len(d.models))
	for i, model := range d.models {
		r.Results[i] = fingerprintCandidate{Model: model.ID, DisplayName: model.DisplayName, Family: model.Family, FamilyName: model.FamilyName, Score: ranking[i]}
		if probabilities != nil {
			r.Results[i].Probability = &probabilities[i]
		}
	}
	slices.SortStableFunc(r.Results, func(a, b fingerprintCandidate) int { return cmp.Compare(b.Score, a.Score) })
	top := r.Results[0]
	r.Prediction, r.PredictionName, r.Probability, r.FamilyPrediction = top.Model, top.DisplayName, top.Probability, top.FamilyName
	return r
}

func sequenceShape(answers [][]int) *fingerprintSequence {
	autocorrelations := make([]float64, len(answers))
	smallSteps := make([]float64, len(answers))
	nearbyPairs := make([]float64, len(answers))
	for k, numbers := range answers {
		x := toFloats(numbers)
		m, variance := meanVariance(x)
		lagged := 0.0
		for i := 1; i < len(x); i++ {
			lagged += (x[i] - m) * (x[i-1] - m)
		}
		autocorrelations[k] = 1
		if variance != 0 {
			autocorrelations[k] = lagged / float64(len(x)-1) / variance
		}
		closePairs, pairs := 0, 0
		for lag := 1; lag <= 3; lag++ {
			pairs += len(numbers) - lag
			for i := lag; i < len(numbers); i++ {
				if absInt(numbers[i]-numbers[i-lag]) <= 20 {
					closePairs++
				}
			}
			if lag == 1 {
				smallSteps[k] = float64(closePairs) / float64(pairs)
			}
		}
		nearbyPairs[k] = float64(closePairs) / float64(pairs)
	}
	s := &fingerprintSequence{Autocorrelation: median(autocorrelations), SmallStepShare: median(smallSteps)}
	s.ModelLike = s.Autocorrelation <= -0.23 || s.SmallStepShare <= 0.05 || median(nearbyPairs) <= 0.07
	return s
}

func softmax(ranking []float64, tau float64) []float64 {
	maximum := tau * slices.Max(ranking)
	weights, total := make([]float64, len(ranking)), 0.0
	for i, score := range ranking {
		weights[i] = math.Exp(tau*score - maximum)
		total += weights[i]
	}
	for i := range weights {
		weights[i] /= total
	}
	return weights
}

func hellingerFeature(numbers []int) []float64 {
	counts := make([]float64, maxValue)
	for i := range counts {
		counts[i] = 0.5
	}
	for _, n := range numbers {
		counts[n-1]++
	}
	return rootShares(counts)
}

// orderedBlockFeature splits the answer into four blocks of 16 value bins, then adds the final digits.
func orderedBlockFeature(numbers []int) []float64 {
	out := make([]float64, 0, 74)
	start := 0
	for i := range 4 {
		size := len(numbers) / 4
		if i < len(numbers)%4 {
			size++
		}
		bins := make([]float64, 16)
		for j := range bins {
			bins[j] = 0.5
		}
		for _, n := range numbers[start : start+size] {
			bins[(n-1)*16/maxValue]++
		}
		out = append(out, rootShares(bins)...)
		start += size
	}
	digits := make([]float64, 10)
	for i := range digits {
		digits[i] = 0.5
	}
	for _, n := range numbers {
		digits[n%10]++
	}
	return append(out, rootShares(digits)...)
}

// positionKernel averages 24 value RBFs and 10 final-digit indicators times three Legendre polynomials
// of the relative position: where in the answer each kind of number tends to appear.
func positionKernel(numbers []int) []float64 {
	n := float64(len(numbers))
	out := make([]float64, 34*3)
	for position, value := range numbers {
		t := (float64(position)+0.5)*2/n - 1
		basis := [3]float64{t, 0.5 * (3*t*t - 1), 0.5 * (5*math.Pow(t, 3) - 3*t)}
		for k := range 34 {
			weight := 0.0
			if k < 24 {
				distance := (float64(value) - (1 + float64(k)*(maxValue-1)/23)) / 20
				weight = math.Exp(-0.5 * distance * distance)
			} else if k-24 == value%10 {
				weight = 1
			}
			for j, b := range basis {
				out[k*3+j] += weight * b / n
			}
		}
	}
	return out
}

// sequenceFeatures describes steps at eight lags, value-bin and final-digit transitions, runs of rises
// and falls, and how many value bins short windows cover.
func sequenceFeatures(numbers []int) []float64 {
	x := toFloats(numbers)
	n := len(x)
	m, variance := meanVariance(x)
	sd := math.Max(math.Sqrt(variance), 1)
	s := make([]float64, n)
	for i, v := range x {
		s[i] = (v - m) / sd
	}
	fraction := func(count int, test func(int) bool) float64 {
		hits := 0
		for i := range count {
			if test(i) {
				hits++
			}
		}
		return float64(hits) / float64(count)
	}
	var out []float64
	for _, lag := range []int{1, 2, 3, 5, 8, 13, 21, 34} {
		count := n - lag
		step := func(i int) int { return numbers[i+lag] - numbers[i] }
		correlation, distance := 0.0, 0.0
		for i := range count {
			correlation += s[i+lag] * s[i]
			distance += math.Abs(float64(step(i)))
		}
		out = append(out, correlation/float64(count), distance/float64(count)/maxValue,
			fraction(count, func(i int) bool { return step(i) > 0 }), fraction(count, func(i int) bool { return step(i) == 0 }),
			fraction(count, func(i int) bool { return absInt(step(i)) <= 5 }), fraction(count, func(i int) bool { return absInt(step(i)) <= 20 }))
	}
	bins, digits := make([]int, n), make([]int, n)
	for i, v := range numbers {
		bins[i], digits[i] = (v-1)*8/maxValue, v%10
	}
	out = append(out, centredTransitions(bins, 8)...)
	out = append(out, centredTransitions(digits, 10)...)
	step := func(i int) int { return numbers[i+1] - numbers[i] }
	out = append(out,
		fraction(n-2, func(i int) bool { return cmp.Compare(step(i+1), 0) == cmp.Compare(step(i), 0) }),
		fraction(n-2, func(i int) bool { return step(i+1) == step(i) }),
		fraction(n-1, func(i int) bool { return numbers[i]%10 == numbers[i+1]%10 }),
		fraction(n-1, func(i int) bool { return math.Abs(s[i+1]-s[i]) > 1 }),
		fraction(n-1, func(i int) bool { return math.Abs(s[i+1]-s[i]) > 2 }))
	for _, width := range []int{4, 8, 16} {
		coverage := 0.0
		for i := 0; i+width <= n; i++ {
			seen := map[int]bool{}
			for _, v := range numbers[i : i+width] {
				seen[(v-1)*16/maxValue] = true
			}
			coverage += float64(len(seen)) / float64(width)
		}
		out = append(out, coverage/float64(n-width+1))
	}
	return out
}

// centredTransitions is the smoothed joint distribution of consecutive symbols minus the product of its marginals.
func centredTransitions(symbols []int, bins int) []float64 {
	joint := make([]float64, bins*bins)
	for i := range joint {
		joint[i] = 0.5
	}
	for i := 1; i < len(symbols); i++ {
		joint[symbols[i-1]*bins+symbols[i]]++
	}
	total := float64(len(symbols)-1) + 0.5*float64(bins*bins)
	for i := range joint {
		joint[i] /= total
	}
	rows, columns := make([]float64, bins), make([]float64, bins)
	for i, v := range joint {
		rows[i/bins] += v
	}
	for b := range columns {
		for a := range bins {
			columns[b] += joint[a*bins+b]
		}
	}
	for i := range joint {
		joint[i] -= rows[i/bins] * columns[i%bins]
	}
	return joint
}

func rootShares(bins []float64) []float64 {
	total := 0.0
	for _, v := range bins {
		total += v
	}
	out := make([]float64, len(bins))
	for i, v := range bins {
		out[i] = math.Sqrt(v / total)
	}
	return out
}

// rank blends a frequency ranking (LDA over the first 128 numbers, nearest references and nuisance-corrected
// centroids) with a positional and sequential discriminant; each part is standardized across candidates.
func (d *detector) rank(answers [][]int) []float64 {
	a := &d.Ranker
	bias := d.vector(a.LDABias)
	var lda, base, positional [][]float64
	full := make([][]float64, len(answers))
	for k, numbers := range answers {
		hellinger, ordered := hellingerFeature(numbers), orderedBlockFeature(numbers)
		full[k] = d.joinBlocks([][]float64{hellinger, ordered}, a.FullParams, []float64{0.75, 0.25})
		head := numbers[:min(128, len(numbers))]
		x := d.joinBlocks([][]float64{hellingerFeature(head), orderedBlockFeature(head)}, a.HeadParams, []float64{0.75, 0.25})
		scores := make([]float64, len(a.LDAWeights))
		for i, row := range a.LDAWeights {
			scores[i] = dot(d.vector(row), x) + bias[i]
		}
		lda = append(lda, zscores(scores))
		base = append(base, d.baseline(hellinger, ordered))
		positional = append(positional, zscores(d.positional(numbers, hellinger, ordered)))
	}
	near := make([]float64, len(a.References))
	for m, references := range a.References {
		distances := make([]float64, len(full))
		for k, x := range full {
			distances[k] = -d.nearestDistance(x, references, d.referenceNorms[m])
		}
		near[m] = median(distances)
	}
	ldaScores := zscores(columnMean(lda))
	nearestScores := zscores(near)
	baselineScores := zscores(columnMean(base))
	frequency := make([]float64, len(ldaScores))
	for i := range frequency {
		frequency[i] = 0.5*ldaScores[i] + 0.25*nearestScores[i] + 0.25*baselineScores[i]
	}
	frequency, sequential := zscores(frequency), zscores(columnMean(positional))
	ranking := make([]float64, len(frequency))
	for i := range ranking {
		ranking[i] = a.Blend.Frequency*frequency[i] + a.Blend.Positional*sequential[i]
	}
	return ranking
}

// baseline compares nuisance-corrected value distributions with the model centroids, and the ordered blocks
// with each prompt environment's model templates.
func (d *detector) baseline(hellinger, orderedBlocks []float64) []float64 {
	h, o := &d.Ranker.Bank.Hellinger, &d.Ranker.Bank.Ordered
	hUnit := unitVector(d.subtractBasis(standardize(hellinger, d.vector(h.Mean), d.vector(h.Scale)), h.Basis))
	marginal := make([]float64, len(h.Centroids))
	for i, row := range h.Centroids {
		marginal[i] = dot(hUnit, d.vector(row))
	}
	centered := standardize(orderedBlocks, d.vector(o.Mean), d.vector(o.Scale))
	raw, projected := unitVector(centered), unitVector(d.subtractBasis(centered, o.Basis))
	templates, nuisance := make([]float64, len(o.Centroids)), make([]float64, len(o.Centroids))
	for i, row := range o.Centroids {
		templates[i] = math.Inf(-1)
		for _, environment := range o.Environments {
			templates[i] = math.Max(templates[i], dot(raw, d.vector(environment[i])))
		}
		nuisance[i] = dot(projected, d.vector(row))
	}
	tz, nz := zscores(templates), zscores(nuisance)
	for i := range tz {
		tz[i] = 0.5*tz[i] + 0.5*nz[i]
	}
	ordered, mz := zscores(tz), zscores(marginal)
	for i := range mz {
		mz[i] = 0.5*mz[i] + 0.5*ordered[i]
	}
	return mz
}

func (d *detector) positional(numbers []int, hellinger, ordered []float64) []float64 {
	p := &d.Ranker.Positional
	bias := d.vector(p.Bias)
	x := d.joinBlocks([][]float64{hellinger, ordered, positionKernel(numbers), sequenceFeatures(numbers)},
		p.Params, []float64{0.6, 0.15, 0.125, 0.125})
	scores := make([]float64, len(p.Weights))
	for k, row := range p.Weights {
		scores[k] = bias[k]
		for i, w := range d.vector(row) {
			scores[k] += w * x[i]
		}
	}
	return scores
}

// joinBlocks standardizes each block, scales it to unit length, weights it by the square root of its share
// and concatenates the blocks.
func (d *detector) joinBlocks(blocks [][]float64, params []detectorScaling, shares []float64) []float64 {
	var out []float64
	for j, block := range blocks {
		weight := math.Sqrt(shares[j])
		for _, v := range unitVector(standardize(block, d.vector(params[j].Mean), d.vector(params[j].Scale))) {
			out = append(out, v*weight)
		}
	}
	return out
}

// nearestDistance is the mean squared distance from x to its seven nearest references.
func (d *detector) nearestDistance(x []float64, references []detectorVector, norms []float64) float64 {
	xx := dot(x, x)
	distances := make([]float64, len(references))
	for i, r := range references {
		distances[i] = math.Max(0, xx+norms[i]-2*dot(x, d.vector(r)))
	}
	slices.Sort(distances)
	return mean(distances[:min(7, len(distances))])
}

func standardize(v, center, scale []float64) []float64 {
	out := make([]float64, len(v))
	for i := range v {
		out[i] = (v[i] - center[i]) / scale[i]
	}
	return out
}

// subtractBasis removes the projections of v onto the basis rows.
func (d *detector) subtractBasis(v []float64, basis []detectorVector) []float64 {
	out := make([]float64, len(v))
	for _, ref := range basis {
		row := d.vector(ref)
		coefficient := dot(v, row)
		for i, value := range row {
			out[i] += coefficient * value
		}
	}
	for i, x := range v {
		out[i] = x - out[i]
	}
	return out
}

func dot(a, b []float64) float64 {
	sum := 0.0
	for i, v := range a {
		sum += v * b[i]
	}
	return sum
}

func mean(a []float64) float64 {
	sum := 0.0
	for _, v := range a {
		sum += v
	}
	return sum / float64(len(a))
}

func unitVector(a []float64) []float64 {
	scale := math.Max(math.Sqrt(dot(a, a)), 1e-12)
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = v / scale
	}
	return out
}

func meanVariance(a []float64) (float64, float64) {
	m := mean(a)
	variance := 0.0
	for _, v := range a {
		variance += (v - m) * (v - m)
	}
	return m, variance / float64(len(a))
}

func zscores(a []float64) []float64 {
	m, variance := meanVariance(a)
	scale := math.Max(math.Sqrt(variance), 1e-12)
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = (v - m) / scale
	}
	return out
}

func columnMean(rows [][]float64) []float64 {
	out := make([]float64, len(rows[0]))
	for i := range out {
		for _, row := range rows {
			out[i] += row[i]
		}
		out[i] /= float64(len(rows))
	}
	return out
}

func median(a []float64) float64 {
	v := slices.Sorted(slices.Values(a))
	i := len(v) / 2
	if len(v)%2 == 1 {
		return v[i]
	}
	return (v[i-1] + v[i]) / 2
}

func absInt(n int) int {
	return max(n, -n)
}

func toFloats(numbers []int) []float64 {
	out := make([]float64, len(numbers))
	for i, n := range numbers {
		out[i] = float64(n)
	}
	return out
}

//go:embed data/lm-detector/shared_detector.bin
var detectorFile []byte

//go:embed data/lm-detector/models.json
var detectorModelsJSON []byte

//go:embed data/lm-detector/LICENSE
var fingerprintLicense string

var detectorRevision = fmt.Sprintf("sha256:%x", sha256.Sum256(detectorFile))

const fingerprintChallengeCount = 3

type detectorVector struct {
	Offset int `json:"$f32"`
	Length int `json:"n"`
}

type detectorScaling struct {
	Mean  detectorVector `json:"mean"`
	Scale detectorVector `json:"scale"`
}

type detectorFeatureBank struct {
	Mean         detectorVector     `json:"feature_mean"`
	Scale        detectorVector     `json:"feature_scale"`
	Basis        []detectorVector   `json:"nuisance_basis"`
	Centroids    []detectorVector   `json:"centroids"`
	Environments [][]detectorVector `json:"environment_centroids"`
}

type detectorModel struct {
	ID            string `json:"id"`
	DisplayName   string `json:"display_name"`
	Family        string `json:"family"`
	FamilyName    string `json:"family_name"`
	ResponseCount int    `json:"response_count"`
}

type detector struct {
	Schema          string         `json:"schema"`
	BaseSHA256      string         `json:"base_sha256"`
	ReferenceSHA256 string         `json:"source_reference_sha256"`
	BankBuiltAt     string         `json:"bank_built_at"`
	ModelIDs        []string       `json:"model_ids"`
	ResponseCounts  detectorVector `json:"response_counts"`
	Ranker          struct {
		HeadParams []detectorScaling  `json:"head_params"`
		FullParams []detectorScaling  `json:"full_params"`
		LDAWeights []detectorVector   `json:"lda_weights"`
		LDABias    detectorVector     `json:"lda_bias"`
		References [][]detectorVector `json:"references"`
		Bank       struct {
			Hellinger detectorFeatureBank `json:"hellinger"`
			Ordered   detectorFeatureBank `json:"ordered_blocks"`
		} `json:"bank"`
		Blend struct {
			Frequency  float64 `json:"frequency"`
			Positional float64 `json:"positional"`
		} `json:"blend"`
		Positional struct {
			Params  []detectorScaling `json:"params"`
			Weights []detectorVector  `json:"weights"`
			Bias    detectorVector    `json:"bias"`
		} `json:"positional"`
	} `json:"ranker"`
	Calibration struct {
		Schema  string  `json:"schema"`
		Method  string  `json:"method"`
		Tau     float64 `json:"tau"`
		Binding struct {
			BaseSHA256      string   `json:"base_sha256"`
			ReferenceSHA256 string   `json:"reference_sha256"`
			ModelIDs        []string `json:"model_ids"`
		} `json:"binding"`
	} `json:"calibration"`
	floats         []float64
	models         []detectorModel
	referenceNorms [][]float64
}

var sharedDetector = decodeDetector(detectorFile, detectorModelsJSON)

// A little-endian header length and padded JSON header precede the float32 byte planes.
func decodeDetector(file, modelsJSON []byte) detector {
	if len(file) < 4 {
		panic("lm-detector: missing detector header")
	}
	headerSize := uint64(binary.LittleEndian.Uint32(file))
	start := (4 + headerSize + 3) &^ 3
	if start > uint64(len(file)) || (uint64(len(file))-start)%4 != 0 {
		panic("lm-detector: truncated detector")
	}
	planes := file[start:]
	count := len(planes) / 4
	var d detector
	decodeJSON(file[4:4+headerSize], &d)
	d.floats = make([]float64, count)
	for i := range d.floats {
		bits := uint32(planes[i]) | uint32(planes[count+i])<<8 | uint32(planes[2*count+i])<<16 | uint32(planes[3*count+i])<<24
		d.floats[i] = float64(math.Float32frombits(bits))
	}
	var bank struct {
		BuiltAt string          `json:"built_at"`
		Models  []detectorModel `json:"models"`
	}
	decodeJSON(modelsJSON, &bank)
	counts := d.vector(d.ResponseCounts)
	if d.Schema != "shared-detector-v2" || bank.BuiltAt != d.BankBuiltAt ||
		len(bank.Models) != len(d.ModelIDs) || len(bank.Models) != len(counts) {
		panic("lm-detector: reference bank does not match the detector")
	}
	for i, m := range bank.Models {
		if m.ID != d.ModelIDs[i] || float64(m.ResponseCount) != counts[i] {
			panic("lm-detector: reference bank does not match the detector")
		}
	}
	c := &d.Calibration
	if c.Schema != "shared-confidence-v2" || c.Method != "ranking-temperature" || !(c.Tau >= 0.001 && c.Tau <= 1000) ||
		c.Binding.BaseSHA256 != d.BaseSHA256 || c.Binding.ReferenceSHA256 != d.ReferenceSHA256 || !slices.Equal(c.Binding.ModelIDs, d.ModelIDs) {
		panic("lm-detector: calibration does not match the detector")
	}
	d.models = bank.Models
	for _, references := range d.Ranker.References {
		norms := make([]float64, len(references))
		for i, r := range references {
			row := d.vector(r)
			norms[i] = dot(row, row)
		}
		d.referenceNorms = append(d.referenceNorms, norms)
	}
	return d
}

func decodeJSON(src []byte, target any) {
	if err := json.Unmarshal(src, target); err != nil {
		panic(fmt.Errorf("lm-detector: %w", err))
	}
}

func (d *detector) vector(ref detectorVector) []float64 {
	if ref.Offset < 0 || ref.Offset > len(d.floats) || ref.Length < 0 || ref.Length > len(d.floats)-ref.Offset {
		panic("lm-detector: float reference out of range")
	}
	end := ref.Offset + ref.Length
	return d.floats[ref.Offset:end:end]
}
