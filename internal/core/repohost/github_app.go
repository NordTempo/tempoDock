package repohost

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/datapanel"
)

// AppJWT signs the token the App itself calls GitHub with (ADR 0031),
// good for nine minutes from t.
func AppJWT(appID int64, key *rsa.PrivateKey, t time.Time) (string, error) {
	enc := base64.RawURLEncoding
	claims, err := json.Marshal(struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}{t.Add(-time.Minute).Unix(), t.Add(9 * time.Minute).Unix(), strconv.FormatInt(appID, 10)})
	if err != nil {
		return "", err
	}
	signing := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("sign GitHub App JWT: %w", err)
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// ParseAppKey reads the App's private key as GitHub gives it, PEM.
func ParseAppKey(b []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("the GitHub App's private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse the GitHub App's private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the GitHub App's private key is not RSA")
	}
	return rk, nil
}

// AppCreated is a GitHub App just made from a manifest.
type AppCreated struct {
	ID            int64   `json:"id"`
	Slug          string  `json:"slug"`
	Name          string  `json:"name"`
	HTMLURL       string  `json:"html_url"`
	Owner         Account `json:"owner"`
	WebhookSecret string  `json:"webhook_secret"`
	PEM           string  `json:"pem"`
	// The App's OAuth client, which checks who installs it (ADR 0066).
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// Account is a GitHub user or organization.
type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"`
}

// Installation is the App installed on an account.
type Installation struct {
	ID                  int64      `json:"id"`
	Account             Account    `json:"account"`
	RepositorySelection string     `json:"repository_selection"`
	HTMLURL             string     `json:"html_url"`
	SuspendedAt         *time.Time `json:"suspended_at"`
}

const maxUserInstallationPages = 10

// ConvertManifest exchanges the code GitHub sent a manifest's creator back
// with for the App and its keys. A code works once.
func (g GitHub) ConvertManifest(ctx context.Context, code string) (AppCreated, error) {
	var out AppCreated
	err := g.call(ctx, http.MethodPost, "/app-manifests/"+code+"/conversions", Cred{}, "the GitHub App's manifest code", &out)
	return out, err
}

// Installations lists where the App is installed.
func (g GitHub) Installations(ctx context.Context, jwt string) ([]Installation, error) {
	var out []Installation
	err := g.call(ctx, http.MethodGet, "/app/installations?per_page=100", Cred{jwt, CredApp}, "the GitHub App's installations", &out)
	return out, err
}

// Installation is one installation of the App.
func (g GitHub) Installation(ctx context.Context, jwt string, id int64) (Installation, error) {
	var out Installation
	err := g.call(ctx, http.MethodGet, "/app/installations/"+strconv.FormatInt(id, 10), Cred{jwt, CredApp}, fmt.Sprintf("installation %d of the GitHub App", id), &out)
	return out, err
}

// RepoInstallation is the installation that covers repo.
func (g GitHub) RepoInstallation(ctx context.Context, jwt, repo string) (Installation, error) {
	var out Installation
	err := g.call(ctx, http.MethodGet, "/repos/"+repo+"/installation", Cred{jwt, CredApp}, "GitHub App installation for "+repo, &out)
	return out, err
}

// AccessToken makes a token for an installation, and says when it expires.
func (g GitHub) AccessToken(ctx context.Context, jwt string, id int64) (string, time.Time, error) {
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	err := g.call(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", Cred{jwt, CredApp},
		fmt.Sprintf("installation %d of the GitHub App", id), &out)
	if err == nil && out.Token == "" {
		err = fmt.Errorf("GitHub returned no token for installation %d", id)
	}
	return out.Token, out.ExpiresAt, err
}

// InstallationRepos lists at most limit of the repositories an
// installation's token reads, and whether there are more.
func (g GitHub) InstallationRepos(ctx context.Context, token string, limit int) ([]Repo, bool, error) {
	var all []Repo
	for page := 1; ; page++ {
		var out struct {
			TotalCount   int    `json:"total_count"`
			Repositories []Repo `json:"repositories"`
		}
		if err := g.call(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=100&page=%d", page),
			Cred{token, CredInstall}, "the installation's repositories", &out); err != nil {
			return nil, false, err
		}
		all = append(all, out.Repositories...)
		switch {
		case len(all) >= limit:
			return all[:limit], out.TotalCount > limit, nil
		case len(out.Repositories) < 100 || len(all) >= out.TotalCount:
			return all, false, nil
		}
	}
}

// UserInstallationRepoCount is how many of an installation's repositories a
// person can access.
func (g GitHub) UserInstallationRepoCount(ctx context.Context, token string, id int64) (int, error) {
	var out struct {
		TotalCount int `json:"total_count"`
	}
	err := g.call(ctx, http.MethodGet, fmt.Sprintf("/user/installations/%d/repositories?per_page=1", id),
		Cred{token, CredUser}, "your repositories in the installation", &out)
	return out.TotalCount, err
}

// InstallationRepoCount is how many repositories an installation covers.
func (g GitHub) InstallationRepoCount(ctx context.Context, token string) (int, error) {
	var out struct {
		TotalCount int `json:"total_count"`
	}
	err := g.call(ctx, http.MethodGet, "/installation/repositories?per_page=1", Cred{token, CredInstall}, "the installation's repositories", &out)
	return out.TotalCount, err
}

// AppClientID is the ID of the App's OAuth client.
func (g GitHub) AppClientID(ctx context.Context, jwt string) (string, error) {
	var out struct {
		ClientID string `json:"client_id"`
	}
	err := g.call(ctx, http.MethodGet, "/app", Cred{jwt, CredApp}, "the GitHub App", &out)
	if err == nil && out.ClientID == "" {
		err = errors.New("GitHub returned no client ID for the GitHub App")
	}
	return out.ClientID, err
}

// CheckClient returns an error when GitHub refuses the App's client secret.
// It asks about a token that can't exist, so it changes nothing.
func (g GitHub) CheckClient(ctx context.Context, clientID, secret string) error {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	body := strings.NewReader(`{"access_token":"ghu_` + strings.Repeat("0", 36) + `"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.api+"/applications/"+url.PathEscape(clientID)+"/token", body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(clientID, secret)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.client.Do(req)
	if err != nil {
		return datapanel.Errorf(apitypes.CodeConflict, "could not reach GitHub: %v; try again", redactURL(err))
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return datapanel.Errorf(apitypes.CodeValidation, "GitHub rejected the client secret for the GitHub App (client %s); generate a new one in the App's settings on GitHub and give it again", clientID)
	}
	return datapanel.Errorf(apitypes.CodeConflict, "GitHub returned %d checking the GitHub App's client secret; try again", resp.StatusCode)
}

// UserOAuth is the App's OAuth client: GitHub's authorize page, where an
// installer proves who they are (ADR 0066), and the code exchange.
func (g GitHub) UserOAuth(clientID, secret, redirect string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: clientID, ClientSecret: secret, RedirectURL: redirect,
		Endpoint: oauth2.Endpoint{AuthURL: g.web + "/login/oauth/authorize", TokenURL: g.web + "/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams},
	}
}

// UserToken exchanges the code GitHub's authorize page (UserOAuth) sent the
// person back with for their token.
func (g GitHub) UserToken(ctx context.Context, cfg *oauth2.Config, code, verifier string) (*oauth2.Token, error) {
	return cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, g.client), code, oauth2.VerifierOption(verifier))
}

// UserInstallations lists the installations a person can access.
func (g GitHub) UserInstallations(ctx context.Context, token string) ([]int64, error) {
	var ids []int64
	for page := 1; page <= maxUserInstallationPages; page++ {
		var out struct {
			Installations []struct {
				ID int64 `json:"id"`
			} `json:"installations"`
		}
		if err := g.call(ctx, http.MethodGet, fmt.Sprintf("/user/installations?per_page=100&page=%d", page),
			Cred{token, CredUser}, "your installations of the GitHub App", &out); err != nil {
			return nil, err
		}
		for _, i := range out.Installations {
			ids = append(ids, i.ID)
		}
		if len(out.Installations) < 100 {
			break
		}
	}
	return ids, nil
}
