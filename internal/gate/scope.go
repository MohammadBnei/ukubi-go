package gate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// scope is what a run compares the tree with. The zero scope is main itself, compared with nothing (a nightly, a
// force-push to main): only what holds the whole tree runs.
type scope struct {
	base string // the merge base of the change
	deps bool   // go.mod or go.sum changed since: a new dependency can break code the change does not touch
}

func (s scope) String() string {
	switch {
	case s.base == "":
		return "main itself, no base to compare with"
	case s.deps:
		return "since " + s.base + ", dependencies changed"
	}
	return "since " + s.base
}

// mainBranch is where every change of a repo starts and ends.
const mainBranch = "origin/main"

// eventBases are where the change of a forge event (its JSON payload) can start, best first; "" is "where HEAD left main".
// A pull request has one start. A push says the commit before it, which can be gone (a force-push) or never have been
// (a new branch's zeros). A schedule and a dispatch say nothing.
func eventBases(payload []byte) ([]string, error) {
	var e struct {
		Before      string `json:"before"`
		PullRequest struct {
			Base struct {
				SHA string `json:"sha"`
			} `json:"base"`
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(payload, &e); err != nil {
		return nil, fmt.Errorf("the event payload: %w", err)
	}
	switch {
	case e.PullRequest.Base.SHA != "":
		return []string{e.PullRequest.Base.SHA}, nil // before "before": GitHub sends both when a pull request gets a push
	case e.Before != "":
		return []string{e.Before, ""}, nil
	}
	return []string{""}, nil
}

// scopeFrom is the scope of the working tree in dir against the first of bases that shares history with HEAD. HEAD on main
// itself has left it nowhere: the zero scope. No base found is an error, and so is a shallow clone, which hides them: the
// gate never checks less in silence.
func scopeFrom(ctx context.Context, dir string, bases []string) (scope, error) {
	shallow, err := git(ctx, dir, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return scope{}, err
	}
	if strings.TrimSpace(shallow) == "true" {
		return scope{}, errors.New("a shallow clone hides where the change starts: check out with fetch-depth: 0")
	}
	head, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return scope{}, err
	}
	var missing error
	for _, base := range bases {
		start, err := git(ctx, dir, "merge-base", cmp.Or(base, mainBranch), "HEAD")
		if err != nil {
			missing = errors.Join(missing, err)
			continue
		}
		if base == "" && start == head {
			return scope{}, nil
		}
		s := scope{base: strings.TrimSpace(start)}
		changed, err := git(ctx, dir, "diff", "--name-only", s.base, "--", "go.mod", "go.sum")
		s.deps = changed != ""
		return s, err
	}
	return scope{}, missing
}
