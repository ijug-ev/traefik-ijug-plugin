package tarpit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func testPlugin(next http.Handler) *tarpit {
	return testPluginWithConfig(CreateConfig(), next)
}

func testPluginWithConfig(config *Config, next http.Handler) *tarpit {
	handler, err := New(context.Background(), next, config, "test")
	if err != nil {
		panic(err)
	}
	return handler.(*tarpit)
}

func testRequest(remoteAddr string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	req.RemoteAddr = remoteAddr
	return req
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() {
		os.Stderr = old
		_ = r.Close()
		_ = w.Close()
	}()
	fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stderr = old
	output, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func TestFirstRequestIsTarpitted(t *testing.T) {
	called := false
	p := testPlugin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, testRequest("192.0.2.10:1234"))

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	if got := rec.Header().Get("Retry-After"); got != "15" {
		t.Fatalf("Retry-After = %q, want 15", got)
	}
	if called {
		t.Fatal("next handler was called")
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want plain text", got)
	}
	if got := rec.Body.String(); got != "Too Many Requests\n" {
		t.Fatalf("body = %q, want default response", got)
	}
	v, ok := p.visits["192.0.2.10"]
	if !ok || v.first.IsZero() || !v.first.Equal(v.last) {
		t.Fatalf("stored visit = %#v, present = %v", v, ok)
	}
}

func TestHTMLResponse(t *testing.T) {
	const page = `<!doctype html><html><body><h1>Bitte warten</h1></body></html>`
	p := testPluginWithConfig(&Config{HTML: page}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, testRequest("192.0.2.10:1234"))

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want HTML", got)
	}
	if got := rec.Body.String(); got != page {
		t.Fatalf("body = %q, want %q", got, page)
	}
	if got := rec.Header().Get("Retry-After"); got != "15" {
		t.Fatalf("Retry-After = %q, want 15", got)
	}
}

func TestWhitespaceHTMLUsesDefaultResponse(t *testing.T) {
	p := testPluginWithConfig(&Config{HTML: " \t\n"}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, testRequest("192.0.2.10:1234"))

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want plain text", got)
	}
	if got := rec.Body.String(); got != "Too Many Requests\n" {
		t.Fatalf("body = %q, want default response", got)
	}
}

func TestLogsOnlyOn429(t *testing.T) {
	const ip = "192.0.2.10"
	for _, tc := range []struct {
		name       string
		first      time.Time
		wantStatus int
		wantLog    string
	}{
		{name: "initial request", wantStatus: http.StatusTooManyRequests, wantLog: "Initial request 192.0.2.10\n"},
		{name: "recent request", first: time.Now().Add(-5 * time.Second), wantStatus: http.StatusTooManyRequests, wantLog: "Initial request 192.0.2.10\n"},
		{name: "routed request", first: time.Now().Add(-16 * time.Second), wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlugin(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				rw.WriteHeader(http.StatusNoContent)
			}))
			if !tc.first.IsZero() {
				p.visits[ip] = visit{first: tc.first, last: tc.first}
			}
			rec := httptest.NewRecorder()

			output := captureStderr(t, func() {
				p.ServeHTTP(rec, testRequest(ip+":1234"))
			})

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if output != tc.wantLog {
				t.Fatalf("log = %q, want %q", output, tc.wantLog)
			}
		})
	}
}

func TestRecentRequestGetsRemainingRetryAfter(t *testing.T) {
	first := time.Now().Add(-5 * time.Second)
	p := testPlugin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	p.visits["192.0.2.10"] = visit{first: first, last: first}
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, testRequest("192.0.2.10:1234"))

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	if got := rec.Header().Get("Retry-After"); got != "10" {
		t.Fatalf("Retry-After = %q, want 10", got)
	}
	if got := p.visits["192.0.2.10"].first; !got.Equal(first) {
		t.Fatalf("first timestamp changed: got %v, want %v", got, first)
	}
}

func TestOldFirstRequestIsRouted(t *testing.T) {
	first := time.Now().Add(-16 * time.Second)
	p := testPlugin(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusNoContent)
	}))
	p.visits["192.0.2.10"] = visit{first: first, last: first}
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, testRequest("192.0.2.10:1234"))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	v := p.visits["192.0.2.10"]
	if !v.first.Equal(first) {
		t.Fatalf("first timestamp changed: got %v, want %v", v.first, first)
	}
	if !v.last.After(first) {
		t.Fatalf("last timestamp was not updated: %v", v.last)
	}
}

func TestCleanupRemovesOnlyExpiredVisits(t *testing.T) {
	now := time.Now()
	p := testPlugin(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusNoContent)
	}))
	p.visits["192.0.2.20"] = visit{first: now.Add(-48 * time.Hour), last: now.Add(-entryTTL)}
	p.visits["192.0.2.10"] = visit{first: now.Add(-16 * time.Second), last: now.Add(-time.Hour)}

	p.ServeHTTP(httptest.NewRecorder(), testRequest("192.0.2.10:1234"))

	if _, ok := p.visits["192.0.2.20"]; ok {
		t.Fatal("expired visit was not removed")
	}
	if _, ok := p.visits["192.0.2.10"]; !ok {
		t.Fatal("active visit was removed")
	}
}

func TestExpiredCurrentRequestStartsOver(t *testing.T) {
	first := time.Now().Add(-48 * time.Hour)
	p := testPlugin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	p.visits["192.0.2.10"] = visit{first: first, last: first}
	rec := httptest.NewRecorder()

	p.ServeHTTP(rec, testRequest("192.0.2.10:1234"))

	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "15" {
		t.Fatalf("status = %d, Retry-After = %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if got := p.visits["192.0.2.10"].first; !got.After(first) {
		t.Fatalf("first timestamp = %v, want a new timestamp", got)
	}
}

func TestRetryAfterRoundsUp(t *testing.T) {
	rec := httptest.NewRecorder()
	p := testPlugin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	captureStderr(t, func() {
		p.reject(rec, "192.0.2.10", time.Millisecond)
	})
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
}

func TestRemoteIP(t *testing.T) {
	for input, want := range map[string]string{
		"192.0.2.10:1234":    "192.0.2.10",
		"[2001:db8::1]:1234": "2001:db8::1",
		"2001:db8::1":        "2001:db8::1",
	} {
		if got := remoteIP(input); got != want {
			t.Errorf("remoteIP(%q) = %q, want %q", input, got, want)
		}
	}
}
