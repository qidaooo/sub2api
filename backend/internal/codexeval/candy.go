package codexeval

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

const candyMaxRuns = 10

var (
	candyResults = map[string][]candyResult{}
	candyRunning = map[string]*candyProgress{}
)

const candyPrompt = `不使用任何外部工具回答以下问题：

在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）

        苹果味  桃子味  西瓜味
圆形       7      9      8
五角星形   7      6      4

可以预先分别指定抽取多少颗圆形糖和多少颗五角星形糖。每种形状内不能挑选口味，且不放回。
请把最终答案单独写在最后一行，格式为“最终答案：数字”，用阿拉伯数字，不加单位。
`

type candyResult struct {
	Info
	ReportedModel   string    `json:"reported_model,omitempty"`
	Status          string    `json:"status"`
	Skipped         bool      `json:"skipped,omitempty"`
	Time            time.Time `json:"time"`
	Model           string    `json:"model"`
	Effort          string    `json:"effort"`
	OK              bool      `json:"ok"`
	Answer          string    `json:"answer,omitempty"`
	Error           string    `json:"error,omitempty"`
	InputTokens     int64     `json:"input_tokens"`
	OutputTokens    int64     `json:"output_tokens"`
	ReasoningTokens int64     `json:"reasoning_tokens"`
	DurationMS      int64     `json:"duration_ms"`
	Attempts        int       `json:"attempts,omitempty"`
}

type candyProgress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Each credential runs serially; different credentials run in parallel.
func runCandy(auth credential, model, effort string, runs int, check func() error) {
	id := auth.ID
	defer func() {
		mu.Lock()
		delete(candyRunning, id)
		mu.Unlock()
	}()
	for range runs {
		mu.Lock()
		stopping := auth.ctx.Err() != nil
		mu.Unlock()
		if stopping {
			return
		}
		r, save := evaluateCandy(auth, model, effort, check)
		if !save {
			return
		}
		mu.Lock()
		candyResults[id] = appendRecent(candyResults[id], r)
		candyRunning[id].Done++
		_ = saveStateLocked()
		mu.Unlock()
	}
}

var errInspectionStopped = errors.New("inspection disabled")

func evaluateCandy(auth credential, model, effort string, check func() error) (candyResult, bool) {
	r := candyResult{Info: auth.info(), Status: "completed", Time: time.Now().UTC(), Model: model, Effort: effort}
	started := time.Now()
	out, attempts, err := askCodex(auth.ctx, auth, model, effort, "", candyPrompt, answerTimeout, nil, check)
	if errors.Is(err, errInspectionStopped) {
		return r, false
	}
	r.Attempts = attempts
	r.ReportedModel = out.ReportedModel
	r.DurationMS = time.Since(started).Milliseconds()
	r.InputTokens, r.OutputTokens, r.ReasoningTokens = out.InputTokens, out.OutputTokens, out.ReasoningTokens
	if err != nil {
		r.Error = truncate(err.Error(), 500)
		r.Status = failedStatus(auth.ctx)
		return r, true
	}
	r.Answer = truncate(out.Answer, 4000)
	var graded bool
	r.OK, graded = gradeCandy(out.Answer)
	if !graded {
		r.Status = "ungraded"
		r.Error = "未找到明确的最终答案，本次不计入正确率。"
	}
	return r, true
}

// Ignore intermediate numbers. Ambiguous replies stay in history but never
// affect the account's quality verdict.
var candyConclusion = regexp.MustCompile(`^(?:(?:最终答案|答案|最少取出|至少取出|最少需要取出)\s*[：:为是]?\s*)?([0-9]+)\s*(?:个(?:糖果)?|颗(?:糖果)?)?[。.!！]?$`)

func gradeCandy(text string) (correct, graded bool) {
	text = strings.TrimSpace(text)
	line := strings.TrimSpace(text[strings.LastIndexByte(text, '\n')+1:])
	line = strings.ReplaceAll(line, "**", "")
	match := candyConclusion.FindStringSubmatch(line)
	if match == nil {
		return false, false
	}
	return match[1] == "21", true
}
