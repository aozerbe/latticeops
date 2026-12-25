package server

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/aozerbe/latticeops/locale"
)

func init() {
	locale.Register(reporterToolCallMessage, reporterToolCallMessage, "")
}

// reporterTriggerText normalizes exact bundled trigger messages, including
// historical stock versions, to English. Operator-authored trigger content is preserved.
func reporterTriggerText(text string, _ locale.Lang) string {
	digest := sha256.Sum256([]byte(text))
	if text == reporterToolCallMessage || isStockReporterTrigger(text) || isLegacyReporterTrigger(text) || hex.EncodeToString(digest[:]) == "2b766affdba89c92772698367e41fc6d570ee25f29964576c0aec96da4d176e6" {
		return reporterToolCallMessage
	}
	return text
}

func isStockReporterTrigger(text string) bool {
	return text == reporterToolCallMessage
}
