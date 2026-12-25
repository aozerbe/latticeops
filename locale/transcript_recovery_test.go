package locale

import "testing"

func TestTranscriptRecoveryDiagnosticLanguages(t *testing.T) {
	const key = "transcript path is not a directory: %s"
	const path = "C:/users/operator/100%/transcripts"
	if _, ok := Raw(En, key); !ok {
		t.Fatal("missing transcript recovery translation")
	}
	if got := Text(En, key, path); got != "transcript path is not a directory: "+path {
		t.Fatalf("diagnostic = %q", got)
	}
}
