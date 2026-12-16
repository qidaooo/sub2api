package codexeval

import "testing"

func TestCandyFinalAnswer(t *testing.T) {
	for _, tc := range []struct {
		text            string
		correct, graded bool
	}{
		{"21", true, true}, {"最少取出**21**个", true, true}, {"答案：21。", true, true},
		{"推理过程得到 20。\n**最终答案：21**\r\n", true, true},
		{"中间算出 21。\n最终答案：22", false, true}, {"121", false, true}, {"210", false, true},
		{"没有 21 个", false, false}, {"21 或 22", false, false}, {"2 1", false, false},
		{"21.5", false, false}, {"-21", false, false}, {"", false, false}, {"21\n不对", false, false},
	} {
		ok, graded := gradeCandy(tc.text)
		if ok != tc.correct || graded != tc.graded {
			t.Errorf("gradeCandy(%q) = (%v, %v), want (%v, %v)", tc.text, ok, graded, tc.correct, tc.graded)
		}
	}
}
