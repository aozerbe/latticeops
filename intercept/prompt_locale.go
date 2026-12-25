package intercept

import "github.com/aozerbe/latticeops/locale"

func init() {
	locale.Register(JudgeContextBoundary, JudgeContextBoundary, "")
	locale.Register(JudgeOutputContract, JudgeOutputContract, "")
	locale.Register(DefaultJudgePrompt, DefaultJudgePrompt, "")
}
