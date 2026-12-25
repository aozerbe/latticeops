package server

import (
	"archive/zip"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aozerbe/latticeops/locale"
)

func TestRecordsMentionProtocolAndErrors(t *testing.T) {
	refs, err := parseChatMentions("@[finding#12 title] @[company#8 name] @[ip#3 host]")
	if err != nil || len(refs) != 3 || refs[0].Kind != "finding" || refs[1].Kind != "company" || refs[2].Kind != "ip" {
		t.Fatalf("english protocol failed: %+v %v", refs, err)
	}
	// Legacy Chinese wire tokens remain readable for historical DB rows.
	legacy, err := parseChatMentions("@[漏洞#12 title] @[企业#8 name]")
	if err != nil || len(legacy) != 2 || legacy[0].Kind != "finding" || legacy[1].Kind != "company" {
		t.Fatalf("legacy protocol changed: %+v %v", legacy, err)
	}
	_, err = parseChatMentions("@[finding#0]")
	var input *chatMentionInputError
	if !errors.As(err, &input) || !strings.Contains(locale.ErrorMessage(locale.En, err), "Invalid reference ID") {
		t.Fatalf("validation error=%v", err)
	}
	missing := newChatMentionInputError("Referenced %s #%d does not exist or has the wrong type; remove it and select again", locale.NewError(chatMentionLabel("finding")), 42)
	if got := locale.ErrorMessage(locale.En, missing); !strings.Contains(got, "Finding #42") {
		t.Fatalf("nested record label=%q", got)
	}
	raw := "Untouched user text 100%"
	if got, err := composeChatMentionMessageForLanguage(nil, raw, locale.En); err != nil || got != raw {
		t.Fatalf("plain user message changed: %q %v", got, err)
	}
	bounded := boundChatMentionValueForLanguage(map[string]any{"content": raw, "long": strings.Repeat("x", 16001)}, locale.En).(map[string]any)
	if bounded["content"] != raw || !strings.HasSuffix(bounded["long"].(string), "[Field too long; truncated]") {
		t.Fatal("content or generated truncation marker changed incorrectly")
	}
}

func TestRecordsGoalConstraintValidation(t *testing.T) {
	m := &Manager{tasks: map[string]*Task{"7": {ID: "7"}}}
	s := &Server{m: m, engine: NewEngine(m)}
	for _, tc := range []struct {
		handler http.HandlerFunc
		key     string
	}{{s.addGoal, "Goal text must not be empty"}, {s.addConstraint, "Constraint text must not be empty"}} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/tasks/7/record", strings.NewReader(`{"text":""}`))
		req.SetPathValue("id", "7")
		tc.handler(&localeWriter{rec, locale.En}, req)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), tc.key) {
			t.Fatalf("en validation=%d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestRecordsZipErrorsPreserveNames(t *testing.T) {
	name := "custom 100%/SKILL.md"
	err := checkSkillZipMethods([]skillZipEntry{{f: &zip.File{FileHeader: zip.FileHeader{Method: zipMethodDeflate64}}, name: name}})
	if err == nil {
		t.Fatal("unsupported method accepted")
	}
	msg := locale.ErrorMessage(locale.En, err)
	if !strings.Contains(msg, "Deflate64") || !strings.Contains(msg, name) || !strings.Contains(msg, "zip -r") {
		t.Fatalf("method, path, or repair instruction lost: %q", msg)
	}
	_, err = newSkillZipReader([]byte("not a zip"))
	if err == nil || !strings.Contains(locale.ErrorMessage(locale.En, err), "ZIP") {
		t.Fatalf("decode error=%v", err)
	}
}
