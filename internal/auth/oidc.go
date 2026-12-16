package auth

import (
	"context"
	"fmt"
	"sync"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// oidcProvider is a generic OpenID Connect authorization-code login, used
// for Google and Entra ID. Discovery (and therefore network access) happens
// lazily on first use so the server can boot with an IdP temporarily down.
type oidcProvider struct {
	name         string
	issuerURL    string
	clientID     string
	clientSecret string
	redirectURL  string

	mu       sync.Mutex
	lazy     func() (*oidc.IDTokenVerifier, *oauth2.Config, error)
	verifier *oidc.IDTokenVerifier
	config   *oauth2.Config
}

func newOIDCProvider(name, issuerURL, clientID, clientSecret, redirectURL string) *oidcProvider {
	p := &oidcProvider{
		name:         name,
		issuerURL:    issuerURL,
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURL:  redirectURL,
	}
	p.lazy = func() (*oidc.IDTokenVerifier, *oauth2.Config, error) {
		ctx := context.Background()
		provider, err := oidc.NewProvider(ctx, issuerURL)
		if err != nil {
			return nil, nil, fmt.Errorf("%s discovery: %w", name, err)
		}
		cfg := &oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
		}
		return provider.Verifier(&oidc.Config{ClientID: clientID}), cfg, nil
	}
	return p
}

// NewGoogle builds Google OAuth login (OpenID Connect).
func NewGoogle(clientID, clientSecret, redirectURL string) Provider {
	return newOIDCProvider("google", "https://accounts.google.com", clientID, clientSecret, redirectURL)
}

// NewEntra builds Microsoft Entra ID login for a single tenant.
func NewEntra(tenant, clientID, clientSecret, redirectURL string) Provider {
	return newOIDCProvider("entra",
		fmt.Sprintf("https://login.microsoftonline.com/%s/v2.0", tenant),
		clientID, clientSecret, redirectURL)
}

func (p *oidcProvider) ensure() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.verifier != nil {
		return nil
	}
	v, cfg, err := p.lazy()
	if err != nil {
		return err
	}
	p.verifier, p.config = v, cfg
	return nil
}

func (p *oidcProvider) Name() string { return p.name }

func (p *oidcProvider) AuthURL(state string) (string, error) {
	if err := p.ensure(); err != nil {
		return "", err
	}
	return p.config.AuthCodeURL(state), nil
}

// idTokenClaims are the subset of standard OIDC claims we consume.
type idTokenClaims struct {
	Subject string `json:"sub"`
	Email   string `json:"email"`
	Name    string `json:"name"`
	Picture string `json:"picture"`
}

func (p *oidcProvider) Exchange(ctx context.Context, code string) (*Claims, error) {
	if err := p.ensure(); err != nil {
		return nil, err
	}
	tok, err := p.config.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("%s token exchange: %w", p.name, err)
	}
	rawIDToken, ok := tok.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return nil, fmt.Errorf("%s: no id_token in response", p.name)
	}
	idToken, err := p.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("%s id_token verification: %w", p.name, err)
	}
	var c idTokenClaims
	if err := idToken.Claims(&c); err != nil {
		return nil, fmt.Errorf("%s id_token claims: %w", p.name, err)
	}
	if c.Subject == "" || c.Email == "" {
		return nil, fmt.Errorf("%s: id_token missing sub or email", p.name)
	}
	return &Claims{
		Provider: p.name,
		Subject:  c.Subject,
		Email:    c.Email,
		Name:     c.Name,
		Picture:  c.Picture,
	}, nil
}
