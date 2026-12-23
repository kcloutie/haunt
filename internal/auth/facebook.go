package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// facebookAPIVersion pins the Graph API version used for login. v27.0 is the
// latest release (November 2026); Meta removes versions roughly two years
// after release, so this pin must be raised before its retirement date.
const facebookAPIVersion = "v27.0"

// facebookProvider is a Facebook login backend. Unlike GitHub, Facebook
// answers the token endpoint with a url-encoded or JSON success body and
// reports failures as JSON error objects (sometimes under HTTP 200), so the
// exchange is done by hand rather than through oauth2's token client.
type facebookProvider struct {
	config     oauth2.Config // auth URL and OAuth client credentials
	appSecret  string        // app secret, used for appsecret_proof
	apiBase    string        // Graph API base; overridable in tests
	httpClient *http.Client
}

// NewFacebook builds a Facebook provider. The redirect URL must match the
// value registered in the Meta app dashboard exactly.
func NewFacebook(clientID, clientSecret, redirectURL string) *facebookProvider {
	return newFacebookProvider(clientID, clientSecret, redirectURL, "https://graph.facebook.com/"+facebookAPIVersion)
}

func newFacebookProvider(clientID, clientSecret, redirectURL, apiBase string) *facebookProvider {
	return &facebookProvider{
		config: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Scopes:       []string{"email", "public_profile"},
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://www.facebook.com/" + facebookAPIVersion + "/dialog/oauth",
				TokenURL: apiBase + "/oauth/access_token",
			},
		},
		appSecret:  clientSecret,
		apiBase:    apiBase,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (p *facebookProvider) Name() string { return "facebook" }

// AuthURL builds the Facebook dialog URL carrying the CSRF state.
func (p *facebookProvider) AuthURL(state string) (string, error) {
	return p.config.AuthCodeURL(state), nil
}

// Exchange trades an authorization code for claims verified against the
// Graph API. Login is rejected when the profile carries no email: an
// unverified identity cannot be tied to a household account.
func (p *facebookProvider) Exchange(ctx context.Context, code string) (*Claims, error) {
	token, err := p.exchangeToken(ctx, code)
	if err != nil {
		return nil, err
	}
	return p.fetchProfile(ctx, token)
}

// exchangeToken trades the code for an access token. Facebook answers with a
// JSON error object on failure, including under HTTP 200; success bodies are
// decoded by shape (see facebookAccessToken). Credentials ride in the POST
// form body (standard OAuth2, accepted by Graph) so they never enter a URL
// that transport errors echo back to the visitor.
func (p *facebookProvider) exchangeToken(ctx context.Context, code string) (string, error) {
	form := url.Values{
		"client_id":     {p.config.ClientID},
		"client_secret": {p.config.ClientSecret},
		"redirect_uri":  {p.config.RedirectURL},
		"code":          {code},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("facebook: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("facebook: token exchange request failed: %w", transportError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("facebook: read token response: %w", err)
	}
	if msg, code := facebookError(body); msg != "" {
		return "", fmt.Errorf("facebook: token exchange failed: %s (code %d)", msg, code)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("facebook: token exchange returned %s", resp.Status)
	}
	token, err := facebookAccessToken(body)
	if err != nil {
		return "", fmt.Errorf("facebook: parse token response: %w", err)
	}
	if token == "" {
		return "", fmt.Errorf("facebook: token response missing access_token")
	}
	return token, nil
}

// facebookAccessToken extracts the access token from a Graph token response.
// Success is usually url-encoded ("access_token=...&token_type=bearer"), but
// Graph also answers with a JSON object, so the body is decoded by shape
// rather than trusting Content-Type. Error envelopes are handled earlier (see
// facebookError).
func facebookAccessToken(body []byte) (string, error) {
	trimmed := bytes.TrimSpace(body)
	if bytes.HasPrefix(trimmed, []byte("{")) {
		var payload struct {
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(trimmed, &payload); err != nil {
			return "", err
		}
		return payload.AccessToken, nil
	}
	vals, err := url.ParseQuery(string(trimmed))
	if err != nil {
		return "", err
	}
	return vals.Get("access_token"), nil
}

// fetchProfile reads the identity fields from Graph. The bearer token rides
// in both the Authorization header and, when an app secret is configured, an
// HMAC-SHA256 appsecret_proof so Meta can verify the caller is the app.
func (p *facebookProvider) fetchProfile(ctx context.Context, token string) (*Claims, error) {
	q := url.Values{"fields": {"id,name,email"}}
	if p.appSecret != "" {
		q.Set("appsecret_proof", appSecretProof(p.appSecret, token))
	}
	endpoint := p.apiBase + "/me?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("facebook: build profile request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("facebook: profile request failed: %w", transportError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("facebook: read profile response: %w", err)
	}
	if msg, code := facebookError(body); msg != "" {
		return nil, fmt.Errorf("facebook: profile request failed: %s (code %d)", msg, code)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("facebook: profile request returned %s", resp.Status)
	}
	var profile struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal(body, &profile); err != nil {
		return nil, fmt.Errorf("facebook: parse profile response: %w", err)
	}
	if profile.ID == "" {
		return nil, fmt.Errorf("facebook: profile response missing id")
	}
	if profile.Email == "" {
		return nil, fmt.Errorf("facebook: account has no verified email")
	}
	return &Claims{
		Provider: p.Name(),
		Subject:  profile.ID,
		Email:    profile.Email,
		Name:     profile.Name,
	}, nil
}

// appSecretProof is the hex HMAC-SHA256 of the access token keyed by the app
// secret, as required when an app enforces secure calls.
func appSecretProof(secret, token string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// transportError reduces a failed round trip to its cause. Go's *url.Error
// embeds the full request URL, whose query carries appsecret_proof; callback
// errors are shown to visitors (see Flow.Callback), so the URL must not
// survive into error text.
func transportError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// facebookError extracts (message, code) from a Graph API error envelope.
// Facebook returns these under HTTP 200 for some failures, so the body is
// checked before the status. Absent or unparseable bodies yield an empty
// message.
func facebookError(body []byte) (string, int) {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return "", 0
	}
	return envelope.Error.Message, envelope.Error.Code
}
