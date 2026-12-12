package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTheStoreFilesGrantsByServerAndClientsByIssuer(t *testing.T) {
	dir := t.TempDir()
	s := Open(filepath.Join(dir, "data")) // a directory that is not there yet

	if g, err := s.Grant("https://a.example/mcp"); g != nil || err != nil {
		t.Fatalf("an empty store answered %v, %v", g, err)
	}
	if _, err := os.Stat(s.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reading created the file")
	}

	a := Grant{Issuer: "https://as.example", AccessToken: "at-a", RefreshToken: "rt-a", Requested: []string{"r"},
		Expiry: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)}
	if err := s.PutGrant("https://a.example/mcp", a); err != nil {
		t.Fatal(err)
	}
	if err := s.PutGrant("https://b.example/mcp", Grant{AccessToken: "at-b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRegistration("https://as.example", Registration{ClientID: "c1", RedirectURI: "http://localhost:1/callback"}); err != nil {
		t.Fatal(err)
	}

	// Read back by another handle on the same file, as another process would.
	again := Open(filepath.Join(dir, "data"))
	got, err := again.Grant("https://a.example/mcp")
	if err != nil || !reflect.DeepEqual(*got, a) {
		t.Fatalf("read back %+v, %v", got, err)
	}
	if g, _ := again.Grant("https://a.example"); g != nil {
		t.Error("a grant was found under an address it was not filed under")
	}
	if r, _ := again.Registration("https://as.example"); r == nil || r.ClientID != "c1" {
		t.Errorf("registration read back as %+v", r)
	}
	if r, _ := again.Registration("https://as.example/"); r != nil {
		t.Error("a registration was found under another issuer's name")
	}
	if list, _ := again.Servers(); !reflect.DeepEqual(list, []string{"https://a.example/mcp", "https://b.example/mcp"}) {
		t.Errorf("servers %v", list)
	}

	// The file holds refresh tokens, and is readable by its owner only.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(s.Path())
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("mode %v, %v", info.Mode().Perm(), err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "data", FileName+".*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}

	// Scopes found missing accumulate, once each, and only on a grant that is there.
	for _, more := range [][]string{{"w1"}, {"w1", "w2"}, {}} {
		if err := again.Want("https://a.example/mcp", more); err != nil {
			t.Fatal(err)
		}
	}
	if err := again.Want("https://nobody.example/mcp", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Grant("https://a.example/mcp")
	if !reflect.DeepEqual(got.Wanted, []string{"w1", "w2"}) {
		t.Errorf("wanted %v", got.Wanted)
	}
	if g, _ := s.Grant("https://nobody.example/mcp"); g != nil {
		t.Error("wanting a scope made a grant out of nothing")
	}

	if had, _ := s.DeleteGrant("https://a.example/mcp"); !had {
		t.Error("the grant was not there to delete")
	}
	if had, _ := s.DeleteGrant("https://a.example/mcp"); had {
		t.Error("the grant was deleted twice")
	}
	if g, _ := again.Grant("https://b.example/mcp"); g == nil || g.AccessToken != "at-b" {
		t.Error("deleting one grant disturbed another")
	}
}

func TestAStoreThisBuildCannotReadIsAnErrorAndIsNotOverwritten(t *testing.T) {
	for name, content := range map[string]string{
		"a later version": `{"version": 2, "grants": {}}`,
		"not JSON":        `access_token=at-1`,
	} {
		s := Open(t.TempDir())
		if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Grant("https://a.example/mcp"); err == nil {
			t.Errorf("%s: read without complaint", name)
		}
		if err := s.PutGrant("https://a.example/mcp", Grant{AccessToken: "x"}); err == nil {
			t.Errorf("%s: written over", name)
		}
		if raw, _ := os.ReadFile(s.Path()); string(raw) != content {
			t.Errorf("%s: the file was changed to %q", name, raw)
		}
	}
}

func TestTwoProcessesChangingTheStoreDoNotUndoEachOther(t *testing.T) {
	dir := t.TempDir()
	// Two handles are two processes as far as the store's own mutex goes: only
	// the lock file stands between them.
	a, b := Open(dir), Open(dir)
	const each = 40
	var wg sync.WaitGroup
	for i, s := range []*Store{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < each; n++ {
				server := fmt.Sprintf("https://%d-%d.example/mcp", i, n)
				if err := s.PutGrant(server, Grant{AccessToken: "t"}); err != nil {
					t.Errorf("put: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	list, err := a.Servers()
	if err != nil || len(list) != 2*each {
		t.Fatalf("%d grants survived of %d written, %v", len(list), 2*each, err)
	}
	if _, err := os.Stat(a.Path() + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Error("the lock file was left behind")
	}
}

func TestALockItsOwnerDiedHoldingDoesNotStopTheStore(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	lock := s.Path() + ".lock"
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// An old lock is taken over.
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := s.PutGrant("https://a.example/mcp", Grant{AccessToken: "a"}); err != nil {
		t.Fatal(err)
	}
	if time.Since(began) > time.Second {
		t.Errorf("a stale lock was waited on for %s", time.Since(began))
	}

	// A fresh one that is never released is waited on, and then the change is
	// made anyway: what is being filed may be a refresh token already rotated.
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	oldWait := lockWait
	lockWait = 80 * time.Millisecond
	defer func() { lockWait = oldWait }()
	if err := s.PutGrant("https://b.example/mcp", Grant{AccessToken: "b"}); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.Servers(); len(list) != 2 {
		t.Fatalf("grants %v", list)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Error("a lock that belongs to somebody else was removed")
	}
}

// granted is a world in which a login has already happened, and a source for
// its server whose clock the test holds.
func granted(t *testing.T) (*world, *Source, *time.Time) {
	t.Helper()
	w := newWorld(t)
	w.as.clients["c"] = &fakeClient{}
	if _, err := w.login(t, Settings{ClientID: "c"}, nil); err != nil {
		t.Fatal(err)
	}
	src, err := NewSource(w.store, w.rs.mcp(), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	src.now = func() time.Time { return now }
	return w, src, &now
}

func bearer(params string) []string { return []string{"Bearer " + params} }

func TestATokenIsRenewedBeforeItExpiresAndTheRenewalIsKept(t *testing.T) {
	w, src, now := granted(t)
	ctx := context.Background()
	first, err := src.Token(ctx)
	if err != nil || first == "" {
		t.Fatalf("token %q, %v", first, err)
	}
	asked := len(w.as.tokens)
	if again, _ := src.Token(ctx); again != first || len(w.as.tokens) != asked {
		t.Fatal("a token with an hour left was renewed")
	}

	before, _ := w.store.Grant(w.rs.mcp())
	*now = now.Add(time.Hour - 10*time.Second) // inside the margin
	second, err := src.Token(ctx)
	if err != nil || second == first || second == "" {
		t.Fatalf("near expiry the token was %q (was %q), %v", second, first, err)
	}
	form := w.as.lastToken()
	if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != before.RefreshToken ||
		form.Get("resource") != w.rs.mcp() || form.Get("client_id") != "c" {
		t.Errorf("renewal request %v", form)
	}
	after, _ := w.store.Grant(w.rs.mcp())
	if after.AccessToken != second || after.RefreshToken == before.RefreshToken || after.RefreshToken == "" {
		t.Errorf("the rotated refresh token was not kept: before %q, after %q", before.RefreshToken, after.RefreshToken)
	}
	if !after.Expiry.After(*now) || !reflect.DeepEqual(after.Requested, before.Requested) || after.Issuer != before.Issuer {
		t.Errorf("the renewed grant lost something: %+v", after)
	}

	// Many calls noticing the expiry at once make one renewal: a refresh token
	// spent twice is a refused one.
	*now = now.Add(2 * time.Hour)
	asked = len(w.as.tokens)
	var wg sync.WaitGroup
	tokens := make([]string, 8)
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tokens[i], _ = src.Token(ctx)
		}()
	}
	wg.Wait()
	// The clock is held, so the renewed token is itself "expired" and each
	// call renews in turn — what matters is that none of them was refused.
	for i, tk := range tokens {
		if tk == "" || tk == second {
			t.Errorf("call %d got %q", i, tk)
		}
	}
	if len(w.as.tokens) == asked {
		t.Error("nothing was renewed")
	}
}

func TestARefusedTokenIsRenewedOnceAndTheCallIsWorthRepeating(t *testing.T) {
	w, src, _ := granted(t)
	ctx := context.Background()
	used, _ := src.Token(ctx)

	retry, err := src.Refused(ctx, http.StatusUnauthorized, bearer(`error="invalid_token"`), used)
	if err != nil || !retry {
		t.Fatalf("retry=%v err=%v", retry, err)
	}
	fresh, _ := src.Token(ctx)
	if fresh == used || fresh == "" {
		t.Fatalf("the token after a refusal is %q, as before", fresh)
	}

	// A refusal of a token that has since been replaced — by another call, or
	// by somebody logging in again — needs no renewal at all.
	asked := len(w.as.tokens)
	retry, err = src.Refused(ctx, http.StatusUnauthorized, bearer(`error="invalid_token"`), used)
	if err != nil || !retry || len(w.as.tokens) != asked {
		t.Fatalf("stale refusal: retry=%v err=%v renewals=%d", retry, err, len(w.as.tokens)-asked)
	}
}

func TestARefusalThatCannotBeRenewedSaysALoginIsNeeded(t *testing.T) {
	ctx := context.Background()
	var need *NeedsLoginError

	t.Run("the authorization server will not renew", func(t *testing.T) {
		w, src, _ := granted(t)
		used, _ := src.Token(ctx)
		w.as.failToken = "invalid_grant"
		retry, err := src.Refused(ctx, http.StatusUnauthorized, bearer(``), used)
		if retry || !errors.As(err, &need) || !strings.Contains(err.Error(), "invalid_grant") || need.Server != w.rs.mcp() {
			t.Fatalf("retry=%v err=%v", retry, err)
		}
	})

	t.Run("there was never a refresh token", func(t *testing.T) {
		w := newWorld(t)
		w.as.clients["c"] = &fakeClient{}
		w.as.noRefresh = true
		if _, err := w.login(t, Settings{ClientID: "c"}, nil); err != nil {
			t.Fatal(err)
		}
		src, _ := NewSource(w.store, w.rs.mcp(), nil)
		used, _ := src.Token(ctx)
		retry, err := src.Refused(ctx, http.StatusUnauthorized, bearer(``), used)
		if retry || !errors.As(err, &need) || !strings.Contains(err.Error(), "no way to renew") {
			t.Fatalf("retry=%v err=%v", retry, err)
		}
	})

	t.Run("nobody ever logged in", func(t *testing.T) {
		w := newWorld(t)
		src, _ := NewSource(w.store, w.rs.mcp(), nil)
		if tk, err := src.Token(ctx); tk != "" || err != nil {
			t.Fatalf("token %q, %v", tk, err)
		}
		retry, err := src.Refused(ctx, http.StatusUnauthorized, bearer(`resource_metadata="x"`), "")
		if retry || !errors.As(err, &need) || !strings.Contains(err.Error(), "nobody has authorized") {
			t.Fatalf("retry=%v err=%v", retry, err)
		}
	})

	t.Run("the authorization server cannot be reached, which is not the same thing", func(t *testing.T) {
		w, src, _ := granted(t)
		used, _ := src.Token(ctx)
		w.as.srv.Close()
		retry, err := src.Refused(ctx, http.StatusUnauthorized, bearer(``), used)
		if retry || err == nil || errors.As(err, &need) {
			t.Fatalf("retry=%v err=%v", retry, err)
		}
		// And a token that is past its time is still handed over: the server,
		// not this clock, is what refuses it.
		if tk, err := src.Token(ctx); tk != used || err != nil {
			t.Fatalf("token %q, %v", tk, err)
		}
	})
}

func TestACallRefusedForScopeIsWrittenDownAndSaysALoginIsNeeded(t *testing.T) {
	w, src, _ := granted(t)
	ctx := context.Background()
	used, _ := src.Token(ctx)
	asked := len(w.as.tokens)

	retry, err := src.Refused(ctx, http.StatusForbidden,
		bearer(`error="insufficient_scope", scope="files:write files:admin"`), used)
	var need *NeedsLoginError
	if retry || !errors.As(err, &need) || !reflect.DeepEqual(need.Scopes, []string{"files:write", "files:admin"}) {
		t.Fatalf("retry=%v err=%v", retry, err)
	}
	if len(w.as.tokens) != asked {
		t.Error("a renewal was tried: it would have come back with the same scopes")
	}
	g, _ := w.store.Grant(w.rs.mcp())
	if !reflect.DeepEqual(g.Wanted, []string{"files:write", "files:admin"}) {
		t.Fatalf("wanted %v", g.Wanted)
	}

	// The next login asks for what the first did and for what was missing.
	w.b = &browser{t: t}
	if _, err := w.login(t, Settings{ClientID: "c"}, func(l *Login) { l.Challenge.Scope = []string{"files:write"} }); err != nil {
		t.Fatal(err)
	}
	if got := w.as.lastAuthorize().Get("scope"); got != "files:write files:read files:admin" {
		t.Errorf("the second login asked for %q", got)
	}
}

func TestARefusalThatIsNotAboutATokenIsLeftAlone(t *testing.T) {
	w, src, _ := granted(t)
	ctx := context.Background()
	used, _ := src.Token(ctx)
	asked := len(w.as.tokens)
	for name, c := range map[string]struct {
		status    int
		challenge []string
	}{
		"a plain 403":             {http.StatusForbidden, nil},
		"a 403 about the token":   {http.StatusForbidden, bearer(`error="invalid_token"`)},
		"a 500":                   {http.StatusInternalServerError, bearer(``)},
		"a 404 with a challenge?": {http.StatusNotFound, bearer(`error="invalid_token"`)},
	} {
		if retry, err := src.Refused(ctx, c.status, c.challenge, used); retry || err != nil {
			t.Errorf("%s: retry=%v err=%v", name, retry, err)
		}
	}
	if len(w.as.tokens) != asked {
		t.Error("a renewal was tried")
	}

	// With no grant, a 401 that asks for something other than a bearer token
	// is somebody else's question.
	empty, _ := NewSource(Open(t.TempDir()), w.rs.mcp(), nil)
	if retry, err := empty.Refused(ctx, http.StatusUnauthorized, []string{`Basic realm="proxy"`}, ""); retry || err != nil {
		t.Errorf("a Basic challenge: retry=%v err=%v", retry, err)
	}
	if retry, err := empty.Refused(ctx, http.StatusUnauthorized, nil, ""); retry || err != nil {
		t.Errorf("a 401 with no challenge: retry=%v err=%v", retry, err)
	}
}

func TestASourceReadsTheGrantOfItsOwnServerAndNoOther(t *testing.T) {
	w, _, _ := granted(t)
	ctx := context.Background()
	for _, other := range []string{
		w.rs.srv.URL + "/other",       // same host, another endpoint
		w.rs.srv.URL,                  // the origin
		w.rs.srv.URL + "/mcp/sub",     // below it
		"https://mcp.example.com/mcp", // another host, same path
		strings.Replace(w.rs.mcp(), "127.0.0.1", "localhost", 1), // another name for the same socket
	} {
		src, err := NewSource(w.store, other, nil)
		if err != nil {
			t.Fatalf("%s: %v", other, err)
		}
		if tk, err := src.Token(ctx); tk != "" || err != nil {
			t.Errorf("a source for %s was given the token for %s", other, w.rs.mcp())
		}
	}
	// The same server, written the ways one server gets written.
	for _, same := range []string{w.rs.mcp() + "?session=1", strings.Replace(w.rs.mcp(), "http://", "HTTP://", 1)} {
		src, err := NewSource(w.store, same, nil)
		if err != nil {
			t.Fatalf("%s: %v", same, err)
		}
		if tk, _ := src.Token(ctx); tk == "" {
			t.Errorf("a source for %s did not find its own grant", same)
		}
	}
	if _, err := NewSource(w.store, "http://mcp.example.com/mcp", nil); err == nil {
		t.Error("a source was made for a server reached over plain http")
	}
}
