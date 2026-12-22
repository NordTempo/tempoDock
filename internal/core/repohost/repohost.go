// Package repohost reads repositories where they are hosted: GitHub, GitLab
// and Gitea or Forgejo. It speaks their HTTP APIs, with errors in Dock's
// words, and hands a commit over as a build context. It keeps no state and
// knows no connection, org or project; core says which repository and with
// what token.
package repohost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// CallTimeout bounds one call to a host's API. Reading an archive isn't
// one: it takes as long as its caller's context allows.
const CallTimeout = 15 * time.Second

const maxJSON = 1 << 20

// Deps is what core gives the clients.
type Deps struct {
	// Go starts a goroutine that recovers a panic.
	Go func(what string, fn func())
}

// Client is what the git worker needs from a repository's host: the commit
// a ref names, its files rooted at dir as a tar stream, and a place for the
// deploy's status.
type Client interface {
	Commit(ctx context.Context, repo, ref string, cred Cred) (apitypes.Commit, error)
	Tarball(ctx context.Context, repo, sha string, cred Cred, dir string) (io.ReadCloser, error)
	Status(ctx context.Context, repo, sha string, cred Cred, st Status) error
}

// Cred is what a call authenticates with; without a token it is anonymous.
type Cred struct {
	Token string
	Kind  CredKind
}

// CredKind is whose token it is, so an error says how to get a new one.
type CredKind int

const (
	CredToken   CredKind = iota // one a member gave a connection
	CredInstall                 // a GitHub App installation token (ADR 0031)
	CredApp                     // the App's own JWT (AppJWT)
	CredUser                    // a person's token for the App, checking an install (ADR 0066)
)

// Status is a commit status, in GitHub's fields and states (pending,
// success, failure, error); the other hosts get theirs.
type Status struct {
	State       string `json:"state"`
	TargetURL   string `json:"target_url,omitempty"`
	Description string `json:"description"`
	Context     string `json:"context"`
}

var shaRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// ValidSHA reports whether s is a full commit ID.
func ValidSHA(s string) bool { return shaRe.MatchString(s) }

// ShortSHA is a commit ID as people write it.
func ShortSHA(sha string) string { return sha[:min(7, len(sha))] }

func redactURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		u, _, _ := strings.Cut(ue.URL, "?")
		return fmt.Errorf("%s %s: %w", ue.Op, u, ue.Err)
	}
	return err
}
