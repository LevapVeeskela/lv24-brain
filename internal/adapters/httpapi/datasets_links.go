package httpapi

import (
	"errors"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
)

// Download links (S6 §8, §9; 0.34 for exports and the audit CSV): single
// use, bound to the account that minted them and to one target (a dataset
// job, or a download kind), valid for datasetLinkTTL. A link is the only
// credential of its GET route (a browser download cannot send an
// Authorization header); it is useless once redeemed, after its expiry,
// for another target, or when the credential that minted it was revoked.
// Links live in memory: a restart invalidates them. Every kind shares one
// store, so the account and process limits cover all of them.
const (
	datasetLinkTTL = 15 * time.Minute
	// datasetLinkMax bounds outstanding links of the process (a backstop),
	// datasetUserLinkMax those of one account. A target has at most one
	// live link per account: minting a new one revokes the older unused
	// ones.
	datasetLinkMax     = 1024
	datasetUserLinkMax = 5
	// datasetLinkPrefix, exportLinkPrefix and auditCSVLinkPrefix make links
	// recognisable; the server log redaction covers them
	// (internal/server/logredact.go).
	datasetLinkPrefix  = "dsl_"
	exportLinkPrefix   = "xpl_"
	auditCSVLinkPrefix = "acl_"
)

var errTooManyDatasetLinks = errors.New("too many outstanding download links; use or let one expire (15 minutes)")

// downloadLinks holds the outstanding links of the process.
type downloadLinks struct {
	mu    sync.Mutex
	now   func() time.Time
	links map[string]downloadLink
}

// downloadLink is what a link stands for: who minted it with which
// credential, its target and, for a replayed request (exports, the audit
// CSV), the query and the access-reason headers of the minting request.
type downloadLink struct {
	principal auth.Principal
	grant     *tokenGrant
	target    string
	replay    linkReplay
	expires   time.Time
}

// linkReplay is the part of the minting request a redeemed link replays.
type linkReplay struct {
	query         string
	reason        string
	reasonEncoded string
}

func newDownloadLinks(now func() time.Time) *downloadLinks {
	if now == nil {
		now = time.Now
	}
	return &downloadLinks{now: now, links: map[string]downloadLink{}}
}

// issue mints a dataset link for jobID, bound to principal and the grant it
// used.
func (l *downloadLinks) issue(principal auth.Principal, grant *tokenGrant, jobID string) (string, time.Time, error) {
	return l.issueLink(datasetLinkPrefix, principal, grant, jobID, linkReplay{})
}

// issueLink mints a link with prefix for target. The account's older links
// of the same target are revoked first; then the account and the process
// limits apply.
func (l *downloadLinks) issueLink(prefix string, principal auth.Principal, grant *tokenGrant, target string, replay linkReplay) (string, time.Time, error) {
	raw, err := auth.RandomToken(32)
	if err != nil {
		return "", time.Time{}, err
	}
	link := prefix + raw
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for key, existing := range l.links {
		if !now.Before(existing.expires) {
			delete(l.links, key)
		}
	}
	mine := 0
	for key, existing := range l.links {
		if existing.principal.User.ID != principal.User.ID {
			continue
		}
		if existing.target == target {
			delete(l.links, key)
			continue
		}
		mine++
	}
	if mine >= datasetUserLinkMax || len(l.links) >= datasetLinkMax {
		return "", time.Time{}, errTooManyDatasetLinks
	}
	expires := now.Add(datasetLinkTTL)
	l.links[link] = downloadLink{principal: principal, grant: grant, target: target, replay: replay, expires: expires}
	return link, expires, nil
}

// redeem consumes a link for target. A link presented for another target is
// consumed too: a guessed or leaked link cannot be probed target by target.
func (l *downloadLinks) redeem(link, target string) (downloadLink, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.links[link]
	if !ok {
		return downloadLink{}, false
	}
	delete(l.links, link)
	if !l.now().Before(entry.expires) || entry.target != target {
		return downloadLink{}, false
	}
	return entry, true
}

// revokeJob drops every link of a dataset job (cancel, delete).
func (l *downloadLinks) revokeJob(jobID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, entry := range l.links {
		if entry.target == jobID {
			delete(l.links, key)
		}
	}
}
