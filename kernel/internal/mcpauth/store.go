package mcpauth

// The store: one file in the node's data directory, holding what each
// authorization produced.
//
// It is filed two ways on purpose. A grant belongs to an MCP server and is
// looked up by that server's address and nothing else, so there is no path by
// which the token for one server is presented to another. A client
// registration belongs to an authorization server and is looked up by its
// issuer, because a client id means something only to the server that issued
// it.
//
// It is a plain file with the mode of the node's own token beside it, not an
// entry in an operating system keychain. That keeps the kernel free of a
// per-platform dependency and means the tokens are as protected as the
// directory is — which is the same thing that protects the node's signing key.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"
)

// FileName is the store's file inside a data directory.
const FileName = "mcp-oauth.json"

// Grant is one authorization: a token for one MCP server, and what is needed
// to renew it without asking anyone again.
type Grant struct {
	// Issuer is the authorization server that issued the token. Recorded so a
	// server that later names a different one is noticed rather than obeyed.
	Issuer        string `json:"issuer"`
	TokenEndpoint string `json:"token_endpoint"`
	// Resource is the name the token was asked for, and is asked for again on
	// every renewal.
	Resource string `json:"resource"`

	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	// AuthMethod is how this client proves itself at the token endpoint:
	// "none", "client_secret_basic" or "client_secret_post".
	AuthMethod string `json:"auth_method,omitempty"`

	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	ObtainedAt   time.Time `json:"obtained_at,omitzero"`

	// Granted is what the authorization server said the token covers, when it
	// said; Requested is what was asked for; Wanted is what the MCP server has
	// since refused a call for lacking. The next authorization asks for the
	// union, so stepping up for one tool does not lose the scopes of another.
	Granted   []string `json:"granted,omitempty"`
	Requested []string `json:"requested,omitempty"`
	Wanted    []string `json:"wanted,omitempty"`
}

// Registration is a client id an authorization server issued to this client
// when asked (RFC 7591).
type Registration struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	AuthMethod   string `json:"auth_method,omitempty"`
	// RedirectURI is what was registered. A registration is reused only for
	// the same one: authorization servers match it exactly.
	RedirectURI  string    `json:"redirect_uri"`
	RegisteredAt time.Time `json:"registered_at,omitzero"`
}

type document struct {
	Version int                     `json:"version"`
	Grants  map[string]Grant        `json:"grants"`
	Clients map[string]Registration `json:"clients"`
}

// Store reads and writes the file. Every operation reads it afresh: `aura
// guard login` and a running guard are separate processes on the same file, and
// a guard that only knew what it read at startup would keep presenting a token
// the operator has just replaced.
//
// For the same reason a change is made under a lock file beside the store, not
// only under a mutex: a guard filing a renewal and a login filing a new grant
// each read, change and write the whole document, and without the lock the
// second to write would put back what the first had replaced.
type Store struct {
	path string
	mu   sync.Mutex
}

// How long a change waits for another process's lock, and how old a lock has to
// be before it is taken for one its owner died holding. A change is a read and
// a write of one small file; the real thing takes milliseconds.
var (
	lockWait  = 2 * time.Second
	lockStale = 10 * time.Second
)

// lock takes the lock file and returns what releases it.
//
// It does not fail. A change that could not get the lock goes ahead without it:
// the change in hand may be a refresh token the authorization server has
// already rotated, and losing that to be tidy about a lock would turn a rare
// lost update into a certain lost grant.
func (s *Store) lock() (unlock func()) {
	path := s.path + ".lock"
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }
		}
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > lockStale {
			_ = os.Remove(path)
			continue
		}
		if !errors.Is(err, os.ErrExist) || time.Now().After(deadline) {
			return func() {}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Open returns the store in a data directory. Nothing is read or created until
// it is used.
func Open(dataDir string) *Store {
	return &Store{path: filepath.Join(dataDir, FileName)}
}

// Path is where the store keeps its file.
func (s *Store) Path() string { return s.path }

func (s *Store) read() (*document, error) {
	doc := &document{Version: 1, Grants: map[string]Grant{}, Clients: map[string]Registration{}}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, doc); err != nil {
		return nil, fmt.Errorf("%s is not readable as a token store: %w", s.path, err)
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("%s is a token store of version %d, which this build does not read", s.path, doc.Version)
	}
	if doc.Grants == nil {
		doc.Grants = map[string]Grant{}
	}
	if doc.Clients == nil {
		doc.Clients = map[string]Registration{}
	}
	return doc, nil
}

// write replaces the file in one step, so a reader sees the old document or the
// new one and never half of either.
func (s *Store) write(doc *document) error {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), FileName+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	// CreateTemp makes the file 0600, which is the mode it must keep.
	_, werr := tmp.Write(append(raw, '\n'))
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		// Tried a few times: on Windows a rename over a file another process
		// has open at that instant is refused, and that instant passes.
		for attempt := 0; ; attempt++ {
			if werr = os.Rename(name, s.path); werr == nil || attempt == 5 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if werr != nil {
		_ = os.Remove(name)
		return werr
	}
	return nil
}

// update is read, change, write, with nobody else — in this process or another
// — doing the same in between.
func (s *Store) update(change func(*document) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	defer s.lock()()
	doc, err := s.read()
	if err != nil {
		return err
	}
	if !change(doc) {
		return nil
	}
	return s.write(doc)
}

// Grant returns the grant for the MCP server at this canonical address, or nil.
func (s *Store) Grant(server string) (*Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return nil, err
	}
	g, ok := doc.Grants[server]
	if !ok {
		return nil, nil
	}
	return &g, nil
}

// PutGrant files a grant under the server it is for.
func (s *Store) PutGrant(server string, g Grant) error {
	return s.update(func(d *document) bool {
		d.Grants[server] = g
		return true
	})
}

// DeleteGrant forgets the grant for a server and reports whether there was one.
func (s *Store) DeleteGrant(server string) (bool, error) {
	had := false
	err := s.update(func(d *document) bool {
		_, had = d.Grants[server]
		delete(d.Grants, server)
		return had
	})
	return had, err
}

// Want records scopes a server refused a call for lacking, so that the next
// authorization asks for them too.
func (s *Store) Want(server string, scopes []string) error {
	return s.update(func(d *document) bool {
		g, ok := d.Grants[server]
		if !ok {
			return false
		}
		merged := union(g.Wanted, scopes)
		if len(merged) == len(g.Wanted) {
			return false
		}
		g.Wanted = merged
		d.Grants[server] = g
		return true
	})
}

// Servers lists the servers there is a grant for, sorted.
func (s *Store) Servers() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(doc.Grants))
	for k := range doc.Grants {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// Registration returns the client this authorization server registered, or nil.
func (s *Store) Registration(issuer string) (*Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.read()
	if err != nil {
		return nil, err
	}
	r, ok := doc.Clients[issuer]
	if !ok {
		return nil, nil
	}
	return &r, nil
}

// PutRegistration files a registration under the issuer that made it.
func (s *Store) PutRegistration(issuer string, r Registration) error {
	return s.update(func(d *document) bool {
		d.Clients[issuer] = r
		return true
	})
}

// union is a followed by whatever of b it does not already have, in order.
func union(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, s := range b {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
