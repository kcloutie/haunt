package auth

import "context"

// Claims are the verified identity fields extracted from an OAuth provider.
type Claims struct {
	Provider string // google | entra | github | facebook | dev
	Subject  string // stable provider-side user id
	Email    string // verified by the IdP
	Name     string
	Picture  string
}

// Provider is an OAuth login backend. Implementations must verify identity
// tokens (OIDC) or use verified API fields before returning Claims.
type Provider interface {
	Name() string
	// AuthURL builds the provider authorization URL carrying the CSRF state.
	AuthURL(state string) (string, error)
	// Exchange turns an authorization code into verified claims.
	Exchange(ctx context.Context, code string) (*Claims, error)
}
