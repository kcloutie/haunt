package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/store"
	"golang.org/x/oauth2"
)

// newFacebookTestProvider points a facebookProvider at srv for both the OAuth
// token exchange and the Graph API.
func newFacebookTestProvider(srvURL string) *facebookProvider {
	p := newFacebookProvider("cid", "csecret", srvURL+"/callback", srvURL)
	p.config.Endpoint = oauth2.Endpoint{
		AuthURL:  srvURL + "/dialog/oauth",
		TokenURL: srvURL + "/oauth/access_token",
	}
	return p
}

// TestFacebookAPIVersionPin pins the Graph API version into both URLs a default
// provider builds. The other tests stub endpoints without the version segment,
// so this is the only guard against a silent pin regression; Meta removes
// versions roughly two years after release. Bump the constant and this
// assertion together when raising the pin.
func TestFacebookAPIVersionPin(t *testing.T) {
	if facebookAPIVersion != "v27.0" {
		t.Errorf("facebookAPIVersion = %q; raise to a currently supported version and update this assertion together", facebookAPIVersion)
	}
	p := NewFacebook("cid", "csecret", "https://example.com/callback")
	if want := "https://www.facebook.com/" + facebookAPIVersion + "/dialog/oauth"; p.config.Endpoint.AuthURL != want {
		t.Errorf("AuthURL = %q, want %q", p.config.Endpoint.AuthURL, want)
	}
	if want := "https://graph.facebook.com/" + facebookAPIVersion; p.apiBase != want {
		t.Errorf("apiBase = %q, want %q", p.apiBase, want)
	}
}

func TestFacebookExchangeProfileEmail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/access_token":
			if r.Method != http.MethodPost {
				t.Errorf("token exchange method = %s, want POST", r.Method)
			}
			if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
				t.Errorf("token exchange content-type = %q", ct)
			}
			if err := r.ParseForm(); err != nil {
				t.Errorf("token request not url-encoded: %v", err)
			}
			for key, want := range map[string]string{
				"client_id":     "cid",
				"client_secret": "csecret",
				"code":          "code",
			} {
				if got := r.Form.Get(key); got != want {
					t.Errorf("token param %s = %q, want %q", key, got, want)
				}
			}
			if got := r.Form.Get("redirect_uri"); !strings.HasSuffix(got, "/callback") {
				t.Errorf("token param redirect_uri = %q", got)
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("access_token=tok&token_type=bearer&expires=5184000"))
		case "/me":
			if got := r.Header.Get("Authorization"); got != "Bearer tok" {
				t.Errorf("missing bearer token: %q", got)
			}
			if got := r.URL.Query().Get("fields"); got != "id,name,email" {
				t.Errorf("fields = %q, want id,name,email", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"102030","name":"Ada Lovelace","email":"ada@example.com"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newFacebookTestProvider(srv.URL)
	if got := p.config.RedirectURL; got != srv.URL+"/callback" {
		t.Fatalf("redirect = %q", got)
	}
	claims, err := p.Exchange(context.Background(), "code")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if claims.Subject != "102030" || claims.Email != "ada@example.com" || claims.Name != "Ada Lovelace" {
		t.Errorf("claims = %+v", claims)
	}
	if claims.Provider != "facebook" {
		t.Errorf("provider = %q, want facebook", claims.Provider)
	}
}

func TestFacebookExchangeAppSecretProof(t *testing.T) {
	var proof string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/access_token":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("access_token=tok&token_type=bearer"))
		case "/me":
			proof = r.URL.Query().Get("appsecret_proof")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"1","name":"N","email":"n@example.com"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := newFacebookTestProvider(srv.URL).Exchange(context.Background(), "code"); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	mac := hmac.New(sha256.New, []byte("csecret"))
	mac.Write([]byte("tok"))
	if want := hex.EncodeToString(mac.Sum(nil)); proof != want {
		t.Errorf("appsecret_proof = %q, want %q", proof, want)
	}
}

func TestFacebookExchangeNoEmailFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/access_token":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("access_token=tok&token_type=bearer"))
		case "/me": // public_profile only: no email granted
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"9","name":"No Email"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := newFacebookTestProvider(srv.URL).Exchange(context.Background(), "code"); err == nil {
		t.Fatal("expected error for account without verified email")
	} else if !strings.Contains(err.Error(), "verified email") {
		t.Errorf("err = %v, want mention of verified email", err)
	}
}

func TestFacebookExchangeTokenError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/access_token" {
			t.Errorf("unexpected path after token failure: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Invalid OAuth access token.","type":"OAuthException","code":100}}`))
	}))
	defer srv.Close()

	if _, err := newFacebookTestProvider(srv.URL).Exchange(context.Background(), "bad"); err == nil {
		t.Fatal("expected error for failed token exchange")
	} else if !strings.Contains(err.Error(), "facebook") {
		t.Errorf("err = %v, want facebook-prefixed error", err)
	}
}

// TestFacebookExchangeJSONTokenResponse covers the other Graph quirk: the
// token endpoint can answer success with a JSON object instead of the usual
// url-encoded body, and that token must still be extracted.
func TestFacebookExchangeJSONTokenResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/access_token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"bearer","expires_in":5184000}`))
		case "/me":
			if got := r.Header.Get("Authorization"); got != "Bearer tok" {
				t.Errorf("missing bearer token: %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"102030","name":"Ada Lovelace","email":"ada@example.com"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	claims, err := newFacebookTestProvider(srv.URL).Exchange(context.Background(), "code")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if claims.Subject != "102030" || claims.Email != "ada@example.com" {
		t.Errorf("claims = %+v", claims)
	}
}

// TestFacebookExchangeErrorUnderHTTP200 covers the quirk that forces the
// manual exchange: Graph reports some failures as a JSON error object under
// HTTP 200, which an oauth2 token client would read as success.
func TestFacebookExchangeErrorUnderHTTP200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"message":"Error validating application.","type":"OAuthException","code":100}}`))
	}))
	defer srv.Close()

	if _, err := newFacebookTestProvider(srv.URL).Exchange(context.Background(), "code"); err == nil {
		t.Fatal("expected error for JSON error envelope under HTTP 200")
	} else if !strings.Contains(err.Error(), "Error validating application.") {
		t.Errorf("err = %v, want Graph message surfaced", err)
	}
}

// TestFacebookTransportErrorsHideSecret guards the client-visible error text:
// Flow.Callback reflects exchange errors to visitors, so a failed round trip
// must not echo the request URL carrying client_secret or appsecret_proof.
func TestFacebookTransportErrorsHideSecret(t *testing.T) {
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("access_token=tok&token_type=bearer"))
	}))
	defer token.Close()

	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()

	// Token stage against a closed server: the request carried client_secret.
	p := newFacebookProvider("cid", "csecret", token.URL+"/callback", deadURL)
	p.config.Endpoint = oauth2.Endpoint{AuthURL: token.URL + "/dialog/oauth", TokenURL: deadURL + "/oauth/access_token"}
	if _, err := p.Exchange(context.Background(), "code"); err == nil {
		t.Fatal("expected transport error at token stage")
	} else if strings.Contains(err.Error(), "csecret") || strings.Contains(err.Error(), deadURL) {
		t.Errorf("token-stage error leaks URL: %v", err)
	}

	// Profile stage against a closed server: the URL carries appsecret_proof.
	p2 := newFacebookProvider("cid", "csecret", token.URL+"/callback", deadURL)
	p2.config.Endpoint = oauth2.Endpoint{AuthURL: token.URL + "/dialog/oauth", TokenURL: token.URL + "/oauth/access_token"}
	if _, err := p2.Exchange(context.Background(), "code"); err == nil {
		t.Fatal("expected transport error at profile stage")
	} else if strings.Contains(err.Error(), "appsecret_proof") || strings.Contains(err.Error(), deadURL) {
		t.Errorf("profile-stage error leaks URL: %v", err)
	}
}

func TestFacebookAuthURL(t *testing.T) {
	p := NewFacebook("cid", "sec", "https://haunt.example/auth/facebook/callback")
	u, err := p.AuthURL("st123")
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(u)
	if !strings.HasSuffix(parsed.Host, "facebook.com") || parsed.Query().Get("state") != "st123" {
		t.Errorf("auth URL = %q", u)
	}
	if !strings.Contains(parsed.Query().Get("scope"), "email") {
		t.Errorf("scopes missing email: %q", parsed.RawQuery)
	}
	if got := parsed.Query().Get("redirect_uri"); got != "https://haunt.example/auth/facebook/callback" {
		t.Errorf("redirect_uri = %q", got)
	}
}

// TestFacebookLoginFlow drives the full begin/callback round trip against a
// stub Facebook, including ?next= propagation and user creation.
func TestFacebookLoginFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/access_token":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("access_token=tok&token_type=bearer"))
		case "/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"fb-1","name":"Flow User","email":"flow@example.com"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	defer st.Close()

	sm := NewSessionManager(st, time.Hour, false)
	f := NewFlow(st, sm, []byte("facebook-flow-secret"), nil)
	p := newFacebookTestProvider(srv.URL)
	f.Register(p)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/{provider}/begin", f.Begin)
	mux.HandleFunc("GET /auth/{provider}/callback", f.Callback)
	app := httptest.NewServer(mux)
	defer app.Close()

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	beginResp, err := noRedirect.Get(app.URL + "/auth/facebook/begin?next=/reservations")
	if err != nil {
		t.Fatal(err)
	}
	defer beginResp.Body.Close()
	loc, _ := url.Parse(beginResp.Header.Get("Location"))
	if loc.Path != "/dialog/oauth" {
		t.Fatalf("begin redirect = %q, want stub dialog path", beginResp.Header.Get("Location"))
	}
	state := loc.Query().Get("state")

	req, _ := http.NewRequest(http.MethodGet,
		app.URL+"/auth/facebook/callback?code=c&state="+url.QueryEscape(state), nil)
	for _, c := range beginResp.Cookies() {
		req.AddCookie(c)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("callback status = %d, want 302 (body: %s)", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Location"); got != "/reservations" {
		t.Errorf("redirect = %q, want /reservations", got)
	}

	u, err := st.GetUserByEmail(context.Background(), "flow@example.com")
	if err != nil || u == nil {
		t.Fatalf("user not created: %v", err)
	}
	if v, err := st.GetUserByProviderSubject(context.Background(), "facebook", "fb-1"); err != nil || v.ID != u.ID {
		t.Errorf("identity link = %v, %v; want user %d", v, err, u.ID)
	}
	var session bool
	for _, c := range resp.Cookies() {
		if c.Name == SessionCookieName && c.Value != "" {
			session = true
		}
	}
	if !session {
		t.Error("no session cookie issued")
	}
}
