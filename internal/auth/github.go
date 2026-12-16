package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"golang.org/x/oauth2"
)

// githubProvider is GitHub OAuth login: the token exchange is standard
// OAuth2 and identity comes from the authenticated REST API, not OIDC.
type githubProvider struct {
	config  *oauth2.Config
	apiBase string // https://api.github.com in production; tests override
}

// NewGitHub builds GitHub OAuth login.
func NewGitHub(clientID, clientSecret, redirectURL string) Provider {
	return newGitHubProvider(clientID, clientSecret, redirectURL, "https://api.github.com")
}

func newGitHubProvider(clientID, clientSecret, redirectURL, apiBase string) *githubProvider {
	return &githubProvider{
		config: &oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://github.com/login/oauth/authorize",
				TokenURL: "https://github.com/login/oauth/access_token",
			},
			Scopes: []string{"read:user", "user:email"},
		},
		apiBase: apiBase,
	}
}

func (p *githubProvider) Name() string { return "github" }

func (p *githubProvider) AuthURL(state string) (string, error) {
	return p.config.AuthCodeURL(state), nil
}

type githubUser struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatar_url"`
}

type githubEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

func (p *githubProvider) Exchange(ctx context.Context, code string) (*Claims, error) {
	tok, err := p.config.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("github token exchange: %w", err)
	}
	client := p.config.Client(ctx, tok)

	var u githubUser
	if err := p.get(ctx, client, "/user", &u); err != nil {
		return nil, err
	}
	if u.ID == 0 {
		return nil, fmt.Errorf("github: /user returned no id")
	}
	email := u.Email
	if email == "" {
		// Public profile hides the address; fall back to the verified
		// primary from /user/emails (requires the user:email scope).
		var emails []githubEmail
		if err := p.get(ctx, client, "/user/emails", &emails); err != nil {
			return nil, err
		}
		for _, e := range emails {
			if e.Primary && e.Verified {
				email = e.Email
				break
			}
		}
	}
	if email == "" {
		return nil, fmt.Errorf("github: account has no verified email")
	}
	return &Claims{
		Provider: p.Name(),
		Subject:  strconv.FormatInt(u.ID, 10),
		Email:    email,
		Name:     u.Name,
		Picture:  u.AvatarURL,
	}, nil
}

func (p *githubProvider) get(ctx context.Context, client *http.Client, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("github %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("github %s: status %d: %s", path, resp.StatusCode, body)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("github %s decode: %w", path, err)
	}
	return nil
}
