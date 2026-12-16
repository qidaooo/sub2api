package codexeval

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"time"
)

// Each run sends fingerprintTarget challenges, at most that many at once per credential and
// fingerprintGlobalConcurrency across credentials. A challenge holds its slot through its retries.
const (
	fingerprintTarget             = fingerprintChallengeCount
	fingerprintGlobalConcurrency  = 6
	fingerprintMaxText            = 64000
	fingerprintDefaultConcurrency = fingerprintTarget
	fingerprintMaxConcurrency     = fingerprintTarget
)

type fingerprintChallenge struct {
	Instructions  string `json:"instructions,omitempty"`
	Prompt        string `json:"prompt"`
	ExpectedCount int    `json:"expected_count"`
}

//go:embed data/lm-detector/enrollment-suite.json
var fingerprintSuiteJSON []byte

// fingerprintSuite holds the challenges the reference answers were collected with: 12 prompt environments that
// add a system prompt, a user prefix or nothing to their three challenges.
var fingerprintSuite = func() []fingerprintChallenge {
	var suite []fingerprintChallenge
	for _, c := range mustDecode[[]struct {
		System        string `json:"system"`
		UserPrefix    string `json:"user_prefix"`
		Prompt        string `json:"prompt"`
		ExpectedCount int    `json:"expected_count"`
	}](fingerprintSuiteJSON) {
		prompt := c.Prompt
		if c.UserPrefix != "" {
			prompt = c.UserPrefix + "\n\nFinal task:\n" + c.Prompt
		}
		suite = append(suite, fingerprintChallenge{c.System, prompt, c.ExpectedCount})
	}
	return suite
}()

func fingerprintChallenges() []fingerprintChallenge {
	challenges := make([]fingerprintChallenge, fingerprintTarget)
	for i, j := range rand.Perm(len(fingerprintSuite))[:fingerprintTarget] {
		challenges[i] = fingerprintSuite[j]
	}
	return challenges
}

// fingerprintAliases maps tested models to the candidate that stands for them: the bank enrolls gpt-6.1-sol
// answers under gpt-6-astra, and deepseek-flash serves the model enrolled as deepseek-v4.1-flash-1017.
// The page compares models with the same table.
var fingerprintAliases = map[string]string{"gpt-6.1-sol": "gpt-6-astra", "deepseek-flash": "deepseek-v4.1-flash-1017"}

// FingerprintModelID is the candidate a model name stands for, without a provider prefix such as "openai/".
func FingerprintModelID(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	model = model[strings.LastIndex(model, "/")+1:]
	if alias, ok := fingerprintAliases[model]; ok {
		return alias
	}
	return model
}

type fingerprintSample struct {
	fingerprintChallenge
	ReportedModel string `json:"reported_model,omitempty"`
	Attempts      int    `json:"attempts,omitempty"`
	Text          string `json:"text,omitempty"`
	Error         string `json:"error,omitempty"`
	Parsed        int    `json:"parsed_numbers"`
	Valid         bool   `json:"accepted"`
}

// fingerprintResult stores one completed, partial, failed, or cancelled challenge run.
type fingerprintResult struct {
	recordMeta
	BankBuiltAt      string                  `json:"bank_built_at,omitempty"`
	ModelInBank      bool                    `json:"model_in_bank"`
	DetectorRevision string                  `json:"detector_revision"`
	Concurrency      int                     `json:"concurrency,omitempty"`
	Samples          []fingerprintSample     `json:"samples"`
	Attribution      *fingerprintAttribution `json:"attribution,omitempty"`
}

func (r fingerprintResult) canCompare() bool {
	a := r.Attribution
	return r.Status == "completed" && r.Error == "" && r.ModelInBank && a != nil &&
		a.Used == fingerprintChallengeCount && a.Probability != nil && a.Prediction != "" &&
		a.Decision != "not_model"
}

// summary drops the samples and rankings that only the detail dialog shows.
func (r fingerprintResult) summary() fingerprintResult {
	r.Samples = nil
	if r.Attribution != nil {
		attribution := *r.Attribution
		attribution.Results, attribution.Diagnostics = nil, nil
		r.Attribution = &attribution
	}
	return r
}

type fingerprintProgress struct {
	Model       string `json:"model"`
	Done        int    `json:"done"`
	Total       int    `json:"total"`
	Concurrency int    `json:"concurrency"`
}

var (
	fingerprintSlots   = make(chan struct{}, fingerprintGlobalConcurrency)
	fingerprintResults = map[string][]fingerprintResult{}
	fingerprintRunning = map[string]*fingerprintProgress{}
)

func runFingerprint(ctx context.Context, auth credential, model string, p *fingerprintProgress, check func() error) {
	started := time.Now()
	done := 0
	stopped := false
	r := fingerprintResult{recordMeta: recordMeta{Info: auth.info(), ID: fmt.Sprint(started.UnixNano()), Time: started.UTC(), Model: model}, DetectorRevision: detectorRevision, Concurrency: p.Concurrency}
	r.Status = "completed"
	r.BankBuiltAt = sharedDetector.BankBuiltAt
	r.ModelInBank = slices.Contains(sharedDetector.ModelIDs, FingerprintModelID(model))
	defer func() {
		if ctx.Err() != nil && done < fingerprintTarget {
			r.Status = "cancelled"
		}
		if recovered := recover(); recovered != nil {
			r.Status, r.Error = "failed", fmt.Sprint(recovered)
		}
		r.DurationMS = time.Since(started).Milliseconds()
		mu.Lock()
		defer mu.Unlock()
		delete(fingerprintRunning, auth.ID)
		if stopped {
			return
		}
		fingerprintResults[auth.ID] = appendRecent(fingerprintResults[auth.ID], r)
		_ = saveStateLocked()
	}()
	challenges := fingerprintChallenges()
	jobs := make(chan int, len(challenges))
	for i := range challenges {
		jobs <- i
	}
	close(jobs)
	var collected [fingerprintChallengeCount]collectedFingerprint
	var workers sync.WaitGroup
	for range p.Concurrency {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				select {
				case fingerprintSlots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				result := collectFingerprintSample(ctx, auth, model, challenges[i], check)
				<-fingerprintSlots
				collected[i] = result
				if result.stopped {
					return
				}
				if result.finished {
					mu.Lock()
					p.Done++
					mu.Unlock()
				}
			}
		}()
	}
	workers.Wait()

	var replies []fingerprintReply
	for _, result := range collected {
		if result.stopped {
			stopped = true
		}
		if result.finished {
			done++
		}
		if result.sample.Attempts > 0 {
			r.Samples = append(r.Samples, result.sample)
			replies = append(replies, result.reply)
			r.InputTokens += result.output.InputTokens
			r.OutputTokens += result.output.OutputTokens
			r.ReasoningTokens += result.output.ReasoningTokens
		}
	}
	if stopped {
		return
	}
	r.Attribution = analyzeFingerprint(replies)
	switch {
	case r.Attribution == nil:
		r.Status, r.Error = "failed", "未采集到有效数字序列"
		if n := len(r.Samples); n > 0 && r.Samples[n-1].Error != "" {
			r.Error = r.Samples[n-1].Error
		}
	case r.Attribution.Used < fingerprintChallengeCount:
		r.Status = "partial"
	}
}

type collectedFingerprint struct {
	sample   fingerprintSample
	reply    fingerprintReply
	output   modelResponse
	finished bool
	stopped  bool
}

func collectFingerprintSample(ctx context.Context, auth credential, model string, challenge fingerprintChallenge, check func() error) collectedFingerprint {
	empty := prepareFingerprint("", challenge.ExpectedCount)
	reply := empty
	out, attempts, err := askCodex(ctx, auth, model, "", challenge.Instructions, challenge.Prompt, challengeTimeout, func(answer string) error {
		if len(answer) > fingerprintMaxText {
			reply = empty
			return errors.New("回答过长")
		}
		reply = prepareFingerprint(answer, challenge.ExpectedCount)
		if !reply.Valid() {
			return errors.New("有效数字不足")
		}
		return nil
	}, check)
	sample := fingerprintSample{fingerprintChallenge: challenge, ReportedModel: out.ReportedModel, Attempts: attempts, Text: reply.Text, Parsed: reply.Count(), Valid: reply.Valid()}
	if err != nil {
		sample.Error = truncate(err.Error(), 500)
	}
	return collectedFingerprint{sample: sample, reply: reply, output: out, finished: attempts > 0 && !errors.Is(err, context.Canceled), stopped: errors.Is(err, errInspectionStopped)}
}
