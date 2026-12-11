package httpapi

import (
	"errors"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
)

// Download links of dataset jobs (S6 §8, §9): single use, bound to the
// account that created the job and to the job, valid for datasetLinkTTL.
// A link is the only credential of GET /v1/datasets/{id}/download (a browser
// download cannot send an Authorization header); it is useless once
// redeemed, after its expiry, for another job, or when the credential that
// minted it was revoked. Links live in memory: a restart invalidates them.
const (
	datasetLinkTTL = 15 * time.Minute
	// datasetLinkMax bounds outstanding links of the process (a backstop),
	// datasetUserLinkMax those of one account. A job has at most one live
	// link: minting a new one revokes the older unused ones.
	datasetLinkMax     = 1024
	datasetUserLinkMax = 5
	// datasetLinkPrefix makes links recognisable; the server log redaction
	// covers it (internal/server/logredact.go).
	datasetLinkPrefix = "dsl_"
)

var errTooManyDatasetLinks = errors.New("too many outstanding download links; use or let one expire (15 minutes)")

type datasetLinks struct {
	mu    sync.Mutex
	now   func() time.Time
	links map[string]datasetLink
}

type datasetLink struct {
	principal auth.Principal
	grant     *tokenGrant
	jobID     string
	expires   time.Time
}

func newDatasetLinks(now func() time.Time) *datasetLinks {
	if now == nil {
		now = time.Now
	}
	return &datasetLinks{now: now, links: map[string]datasetLink{}}
}

// issue mints a link for jobID, bound to principal and the grant it used.
// The job's older links are revoked first; then the account and the process
// limits apply.
func (l *datasetLinks) issue(principal auth.Principal, grant *tokenGrant, jobID string) (string, time.Time, error) {
	raw, err := auth.RandomToken(32)
	if err != nil {
		return "", time.Time{}, err
	}
	link := datasetLinkPrefix + raw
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
		switch {
		case existing.jobID == jobID:
			delete(l.links, key)
		case existing.principal.User.ID == principal.User.ID:
			mine++
		}
	}
	if mine >= datasetUserLinkMax || len(l.links) >= datasetLinkMax {
		return "", time.Time{}, errTooManyDatasetLinks
	}
	expires := now.Add(datasetLinkTTL)
	l.links[link] = datasetLink{principal: principal, grant: grant, jobID: jobID, expires: expires}
	return link, expires, nil
}

// redeem consumes a link for jobID. A link presented for another job is
// consumed too: a guessed or leaked link cannot be probed job by job.
func (l *datasetLinks) redeem(link, jobID string) (datasetLink, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.links[link]
	if !ok {
		return datasetLink{}, false
	}
	delete(l.links, link)
	if !l.now().Before(entry.expires) || entry.jobID != jobID {
		return datasetLink{}, false
	}
	return entry, true
}

// revokeJob drops every link of a job (cancel, delete).
func (l *datasetLinks) revokeJob(jobID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, entry := range l.links {
		if entry.jobID == jobID {
			delete(l.links, key)
		}
	}
}
