package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestWebInspection(t *testing.T) {
	c := testConfig(t, "RESTIC_PASSWORD_FILE=/missing/secret-name")
	s := &server{c: c, ctx: t.Context()}
	for _, body := range []string{`{"path":"/outside"}`, `{"snapshot":"unknown","path":"` + c.Music + `"}`} {
		r := httptest.NewRequest("POST", "/api/browse", strings.NewReader(body))
		if _, err := s.snapshotContents(r); err == nil {
			t.Fatal("accepted invalid snapshot or path")
		}
	}
	if _, err := os.Stat(home() + "/calls"); !os.IsNotExist(err) {
		t.Fatal("unexpected restic call")
	}
	r := httptest.NewRequest("POST", "/api/doctor", nil)
	r.Header.Set("Content-Type", "application/json")
	l, err := lock(c, false)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.action(s.diagnose)(w, r)
	l.Release()
	if w.Code != 409 {
		t.Fatalf("busy doctor returned %d", w.Code)
	}
	w = httptest.NewRecorder()
	s.action(s.diagnose)(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret-name") || !strings.Contains(w.Body.String(), "RESTIC_PASSWORD_FILE") {
		t.Fatal("missing or unredacted diagnostic")
	}
}

func TestRunLog(t *testing.T) {
	c := testConfig(t, "")
	p := newProgress(c, "restore", "Restoring")
	p.Step("Reading")
	p.Update("42 files", 50)
	p.Step("Verifying")
	recordAction(c, t.Context(), p, "done", nil)
	var e Entry
	if err := json.Unmarshal(history(c)[0], &e); err != nil {
		t.Fatal(err)
	}
	if len(e.Steps) != 2 || e.Steps[0].Message != "Reading" || e.Steps[1].Message != "Verifying" || e.Steps[1].Time == 0 {
		t.Fatalf("log: %+v", e.Steps)
	}
}
