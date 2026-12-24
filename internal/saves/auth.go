package saves

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed oauth_client.json
var clientJSON []byte

const scope = "https://www.googleapis.com/auth/drive.file" // only files this app created

// Auth keeps the Google sign-in, encrypted for the Windows user.
type Auth struct {
	AuthURL, TokenURL, RevokeURL string
	HTTP                         *http.Client
	file                         string
	id, secret                   string

	mu      sync.Mutex
	refresh string
	access  string
	expires time.Time
}

// NewAuth loads a stored sign-in, if any.
func NewAuth(file string) *Auth {
	a := &Auth{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		RevokeURL: "https://oauth2.googleapis.com/revoke", HTTP: &http.Client{Timeout: 30 * time.Second}, file: file}
	var c struct {
		I struct {
			ID     string `json:"client_id"`
			Secret string `json:"client_secret"`
		} `json:"installed"`
	}
	_ = json.Unmarshal(clientJSON, &c)
	a.id, a.secret = c.I.ID, c.I.Secret
	if b, err := os.ReadFile(file); err == nil {
		if p, err := unprotect(b); err == nil {
			a.refresh = string(p)
		}
	}
	return a
}

// SignedIn reports whether a sign-in is stored.
func (a *Auth) SignedIn() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.refresh != "" }

func (a *Auth) store(refresh string) error {
	b, err := protect([]byte(refresh))
	if err == nil {
		err = os.WriteFile(a.file, b, 0o600)
	}
	if err != nil {
		return errors.New("the sign-in could not be saved: " + err.Error())
	}
	a.refresh = refresh
	return nil
}

// Import takes over the sign-in of the original Save Sync.
func (a *Auth) Import(file string) bool {
	var t struct {
		Refresh string `json:"refresh_token"`
		ID      string `json:"client_id"`
	}
	b, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(b, &t) != nil || t.Refresh == "" || t.ID != a.id {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.store(t.Refresh) == nil
}

type tokenReply struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
	Scope   string `json:"scope"`
	Error   string `json:"error"`
}

func (a *Auth) post(ctx context.Context, u string, v url.Values) (tokenReply, error) {
	var t tokenReply
	req, err := http.NewRequestWithContext(ctx, "POST", u, strings.NewReader(v.Encode()))
	if err != nil {
		return t, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r, err := a.HTTP.Do(req)
	if err != nil {
		return t, errors.New("Google could not be reached")
	}
	defer r.Body.Close()
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&t)
	if r.StatusCode != 200 && t.Error == "" {
		return t, errors.New("Google's sign-in service is not answering properly")
	}
	return t, nil
}

// Token returns a valid access token.
func (a *Auth) Token(ctx context.Context, renew bool) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refresh == "" {
		return "", ErrSignedOut
	}
	if !renew && a.access != "" && time.Until(a.expires) > time.Minute {
		return a.access, nil
	}
	t, err := a.post(ctx, a.TokenURL, url.Values{"client_id": {a.id}, "client_secret": {a.secret}, "refresh_token": {a.refresh}, "grant_type": {"refresh_token"}})
	if err != nil {
		return "", err
	}
	if t.Error == "invalid_grant" {
		a.refresh, a.access = "", ""
		_ = os.Remove(a.file)
		return "", ErrSignedOut
	}
	if t.Access == "" {
		return "", errors.New("Google did not renew the sign-in (" + t.Error + ")")
	}
	a.access, a.expires = t.Access, time.Now().Add(time.Duration(t.Expires)*time.Second)
	return a.access, nil
}

func random() string {
	b := make([]byte, 48)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

const donePage = `<!doctype html><meta charset="utf-8"><title>SteamLookup</title><body style="font:18px/1.5 Segoe UI,sans-serif;background:#1a2530;color:#e8eef3;padding:12vh 10vw"><h1 style="font-weight:600">`

// SignIn runs Google's sign-in in the browser and waits for its answer.
func (a *Auth) SignIn(ctx context.Context, open func(string)) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return errors.New("the sign-in could not be started: " + err.Error())
	}
	back := "http://" + l.Addr().String() + "/"
	state, verifier := random(), random()
	sum := sha256.Sum256([]byte(verifier))
	type answer struct{ code, err string }
	got := make(chan answer, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state { // favicon requests, or a page trying its luck
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if q.Get("code") != "" {
			io.WriteString(w, donePage+"Signed in</h1><p>You can close this tab and go back to SteamLookup.</p>")
		} else {
			io.WriteString(w, donePage+"Not signed in</h1><p>Access was not given. You can close this tab and try again in SteamLookup.</p>")
		}
		select {
		case got <- answer{q.Get("code"), q.Get("error")}:
		default:
		}
	})}
	go func() { _ = srv.Serve(l) }()
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	open(a.AuthURL + "?" + url.Values{"client_id": {a.id}, "redirect_uri": {back}, "response_type": {"code"}, "scope": {scope}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "access_type": {"offline"}, "prompt": {"consent"}}.Encode())
	var ans answer
	select {
	case ans = <-got:
	case <-ctx.Done():
		return errors.New("the sign-in was not finished in time")
	}
	if ans.code == "" {
		return errors.New("Google access was not given")
	}
	t, err := a.post(ctx, a.TokenURL, url.Values{"client_id": {a.id}, "client_secret": {a.secret}, "code": {ans.code}, "code_verifier": {verifier},
		"grant_type": {"authorization_code"}, "redirect_uri": {back}})
	if err != nil {
		return err
	}
	if t.Access == "" || t.Refresh == "" {
		return errors.New("Google did not complete the sign-in (" + t.Error + ")")
	}
	if t.Scope != "" && !strings.Contains(t.Scope, scope) {
		return errors.New("the Drive permission was left unticked. Sign in again and tick it")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.access, a.expires = t.Access, time.Now().Add(time.Duration(t.Expires)*time.Second)
	return a.store(t.Refresh)
}

// SignOut forgets the sign-in here and at Google.
func (a *Auth) SignOut() {
	a.mu.Lock()
	t := a.refresh
	a.refresh, a.access = "", ""
	_ = os.Remove(a.file)
	a.mu.Unlock()
	if t != "" {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = a.post(c, a.RevokeURL, url.Values{"token": {t}})
	}
}
