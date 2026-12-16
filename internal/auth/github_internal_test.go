package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

// newGitHubTestProvider points a githubProvider at srv for both the OAuth
// token exchange and the REST API.
func newGitHubTestProvider(srvURL string) *githubProvider {
	p := newGitHubProvider("cid", "csecret", srvURL+"/callback", srvURL)
	p.config.Endpoint = oauth2.Endpoint{
		AuthURL:  srvURL + "/login/oauth/authorize",
		TokenURL: srvURL + "/login/oauth/access_token",
	}
	return p
}

func TestGitHubExchangeProfileEmail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "tok", "token_type": "bearer",
			})
		case "/user":
			if got := r.Header.Get("Authorization"); got != "Bearer tok" {
				t.Errorf("missing bearer token: %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 42, "name": "Ada", "email": "ada@example.com",
				"avatar_url": "https://avatars.example/42",
			})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	claims, err := newGitHubTestProvider(srv.URL).Exchange(context.Background(), "code")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if claims.Subject != "42" || claims.Email != "ada@example.com" || claims.Name != "Ada" {
		t.Errorf("claims = %+v", claims)
	}
	if claims.Provider != "github" {
		t.Errorf("provider = %q, want github", claims.Provider)
	}
}

func TestGitHubExchangeEmailFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		case "/user": // profile hides the email address
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "name": "Grace"})
		case "/user/emails":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"email": "old@example.com", "primary": false, "verified": true},
				{"email": "grace@example.com", "primary": true, "verified": true},
				{"email": "unverified@example.com", "primary": false, "verified": false},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	claims, err := newGitHubTestProvider(srv.URL).Exchange(context.Background(), "code")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if claims.Email != "grace@example.com" {
		t.Errorf("email = %q, want primary verified grace@example.com", claims.Email)
	}
}

func TestGitHubExchangeNoEmailFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 8})
		case "/user/emails":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := newGitHubTestProvider(srv.URL).Exchange(context.Background(), "code"); err == nil {
		t.Fatal("expected error for account without verified email")
	} else if !strings.Contains(err.Error(), "verified email") {
		t.Errorf("err = %v, want mention of verified email", err)
	}
}

func TestGitHubAuthURL(t *testing.T) {
	p := NewGitHub("cid", "sec", "https://haunt.example/auth/github/callback")
	u, err := p.AuthURL("st123")
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(u)
	if parsed.Host != "github.com" || parsed.Query().Get("state") != "st123" {
		t.Errorf("auth URL = %q", u)
	}
	if !strings.Contains(parsed.Query().Get("scope"), "read:user") {
		t.Errorf("scopes missing read:user: %q", parsed.RawQuery)
	}
}
