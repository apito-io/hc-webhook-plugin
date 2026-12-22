package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	sdk "github.com/apito-io/go-apito-plugin-sdk"
)

var local = URLCheck{AllowHTTP: true, AllowPrivate: true}

func strp(s string) *string { return &s }

func TestStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := st.Create("p1", EndpointInput{URL: strp("https://example.com/hook"), Events: []string{"invoice.*", "invoice.*", " "}}, URLCheck{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ep.Secret, "whsec_") || len(ep.Events) != 1 || !ep.Active {
		t.Fatalf("%+v", ep)
	}
	if pub := ep.Public(); pub["secret"] != nil || !strings.HasSuffix(pub["secret_hint"].(string), ep.Secret[len(ep.Secret)-4:]) {
		t.Fatalf("public view leaks or misses the hint: %v", pub)
	}
	if _, err := st.Create("p1", EndpointInput{URL: strp("http://example.com")}, URLCheck{}); err == nil {
		t.Fatal("http must be refused by default")
	}
	if _, err := st.Create("p1", EndpointInput{URL: strp("https://u:p@example.com")}, URLCheck{}); err == nil {
		t.Fatal("credentials in the URL must be refused")
	}
	if _, err := st.Create("p1", EndpointInput{URL: strp("https://example.com"), Events: []string{"Invoice Paid"}}, URLCheck{}); err == nil {
		t.Fatal("bad event pattern must be refused")
	}

	// Reopen: the file keeps everything.
	st2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.List("p1"); len(got) != 1 || got[0].Secret != ep.Secret {
		t.Fatalf("reload: %+v", got)
	}
	if len(st2.List("p2")) != 0 {
		t.Fatal("projects are separate")
	}

	off := false
	up, err := st2.Update("p1", ep.ID, EndpointInput{Active: &off, EventsSet: true, Events: []string{"*"}}, URLCheck{})
	if err != nil || up.Active || len(up.Events) != 0 {
		t.Fatalf("update: %+v %v", up, err)
	}
	rot, err := st2.Rotate("p1", ep.ID)
	if err != nil || rot.Secret == ep.Secret {
		t.Fatal("rotate must change the secret")
	}
	if err := st2.Delete("p1", ep.ID); err != nil || len(st2.List("p1")) != 0 {
		t.Fatal("delete")
	}
	if err := st2.Delete("p1", ep.ID); err == nil {
		t.Fatal("second delete must fail")
	}
}

func TestSignMatchesReceiverCheck(t *testing.T) {
	body := []byte(`{"id":"1"}`)
	mac := hmac.New(sha256.New, []byte("whsec_x"))
	mac.Write(body)
	if Sign("whsec_x", body) != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("signature")
	}
}

type receiver struct {
	mu     sync.Mutex
	hits   int
	fail   bool
	secret string
	bad    []string
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hits++
	if r.secret != "" && req.Header.Get("X-Apito-Signature") != Sign(r.secret, body) {
		r.bad = append(r.bad, "signature")
	}
	if req.Header.Get("X-Apito-Event-Id") == "" {
		r.bad = append(r.bad, "event id header")
	}
	var env map[string]interface{}
	if json.Unmarshal(body, &env) != nil || env["type"] == nil {
		r.bad = append(r.bad, "body")
	}
	if r.fail {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func TestDispatchFiltersSignsAndSkipsOnRetry(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	good, flaky := &receiver{}, &receiver{fail: true}
	gs, fs := httptest.NewServer(good), httptest.NewServer(flaky)
	defer gs.Close()
	defer fs.Close()
	g, _ := st.Create("p1", EndpointInput{URL: strp(gs.URL), Events: []string{"invoice.*"}}, local)
	f, _ := st.Create("p1", EndpointInput{URL: strp(fs.URL)}, local)
	good.secret, flaky.secret = g.Secret, f.Secret
	_, _ = st.Create("p2", EndpointInput{URL: strp(gs.URL)}, local)

	d := NewDeliverer(local)
	ctx := context.Background()
	evt := sdk.Event{ID: "e1", Type: "invoice.paid", ProjectID: "p1", Attempt: 1, Data: map[string]interface{}{"amount": 1999.0}}
	if err := d.Dispatch(ctx, st, evt); err == nil {
		t.Fatal("a failing endpoint must ask for a retry")
	}
	flaky.mu.Lock()
	flaky.fail = false
	flaky.mu.Unlock()
	evt.Attempt = 2
	if err := d.Dispatch(ctx, st, evt); err != nil {
		t.Fatal(err)
	}
	if good.hits != 1 || flaky.hits != 2 {
		t.Fatalf("good %d (want 1: skipped on retry), flaky %d (want 2)", good.hits, flaky.hits)
	}
	if len(good.bad)+len(flaky.bad) > 0 {
		t.Fatalf("receiver checks: %v %v", good.bad, flaky.bad)
	}
	if err := d.Dispatch(ctx, st, sdk.Event{ID: "e2", Type: "document.created", ProjectID: "p1"}); err != nil || good.hits != 1 {
		t.Fatal("the invoice-only endpoint must skip documents")
	}
	if eps := st.List("p1"); eps[1].LastStatus != http.StatusNoContent || eps[1].LastError != "" {
		t.Fatalf("last delivery not recorded: %+v", eps[1])
	}
	if err := d.Dispatch(ctx, st, sdk.Event{ID: "e3", Type: "test.ping", ProjectID: "p1"}); err != nil || good.hits != 2 {
		t.Fatal("test.ping reaches every active endpoint")
	}
}

func TestPrivateAddressesBlocked(t *testing.T) {
	srv := httptest.NewServer(&receiver{})
	defer srv.Close()
	st, _ := OpenStore(t.TempDir())
	ep, _ := st.Create("p1", EndpointInput{URL: strp(srv.URL)}, URLCheck{AllowHTTP: true})
	d := NewDeliverer(URLCheck{AllowHTTP: true})
	if _, err := d.Post(context.Background(), ep, sdk.Event{ID: "e", Type: "test.ping"}); err == nil || !strings.Contains(err.Error(), "private or local") {
		t.Fatalf("loopback must be refused: %v", err)
	}
	for _, ip := range []string{"10.0.0.1", "192.168.1.1", "169.254.169.254", "100.100.100.200", "::1", "127.0.0.1"} {
		if !blockedIP(net.ParseIP(ip)) {
			t.Fatalf("%s must be blocked", ip)
		}
	}
	if blockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("public address blocked")
	}
}

func TestGuard(t *testing.T) {
	a := &app{}
	h := a.guard(capWrite, func(ctx context.Context, pid string, args map[string]interface{}) (interface{}, error) {
		return pid, nil
	})
	if _, err := h(context.Background(), map[string]interface{}{"context_project_id": "p1", "context_caller_auth_plane": "project_api_key"}); err == nil {
		t.Fatal("API keys must not manage endpoints")
	}
	if _, err := h(context.Background(), map[string]interface{}{"context_project_id": "p1", "context_caller_auth_plane": "console_session", "context_caller_is_project_user": true}); err == nil {
		t.Fatal("app users must not manage endpoints")
	}
	if _, err := h(context.Background(), map[string]interface{}{"context_caller_auth_plane": "console_session"}); err == nil {
		t.Fatal("project required")
	}
	if got, err := h(context.Background(), map[string]interface{}{"context_project_id": "p1", "context_caller_auth_plane": "console_session"}); err != nil || got != "p1" {
		t.Fatalf("%v %v", got, err)
	}
	token := func(caps ...interface{}) map[string]interface{} {
		return map[string]interface{}{"context_project_id": "p1", "context_caller_kind": "access_token", "context_caller_auth_plane": "access_token", "context_caller_capabilities": caps}
	}
	if _, err := h(context.Background(), token("settings.write")); err != nil {
		t.Fatalf("token with settings.write: %v", err)
	}
	if _, err := h(context.Background(), token("settings.read")); err == nil {
		t.Fatal("token without settings.write must be refused")
	}
}

func TestInputFromArgs(t *testing.T) {
	in := inputFromArgs(map[string]interface{}{"body_url": "https://x", "body_events": []interface{}{"a.b", 3}, "body_active": false})
	if *in.URL != "https://x" || !in.EventsSet || len(in.Events) != 1 || *in.Active {
		t.Fatalf("%+v", in)
	}
	if in := inputFromArgs(map[string]interface{}{}); in.EventsSet || in.URL != nil {
		t.Fatal("absent fields stay unchanged")
	}
}

func TestStoreImportsLegacyFileOnce(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"projects":{"p1":[{"id":"wh_old","url":"https://example.com/a","events":["invoice.*"],"active":true,"secret":"whsec_0123456789abcdef","created_at":"2026-12-01T00:00:00Z","last_status":200}]}}`
	if err := os.WriteFile(filepath.Join(dir, "endpoints.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := st.List("p1")
	if len(got) != 1 || got[0].ID != "wh_old" || got[0].Secret != "whsec_0123456789abcdef" || got[0].LastStatus != 200 || len(got[0].Events) != 1 {
		t.Fatalf("imported: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "endpoints.json")); !os.IsNotExist(err) {
		t.Fatal("legacy file must be renamed after import")
	}
	if _, err := os.Stat(filepath.Join(dir, "webhooks.db")); err != nil {
		t.Fatalf("webhooks.db missing: %v", err)
	}
	if err := st.Delete("p1", "wh_old"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if n := len(st2.List("p1")); n != 0 {
		t.Fatalf("a deleted endpoint came back from the legacy file: %d", n)
	}
}
