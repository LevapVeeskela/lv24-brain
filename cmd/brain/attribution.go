package main

import (
	"errors"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// agentProvenanceFromFlags builds the provenance of an agent CLI write from
// --session and --harness. The pair is all-or-nothing: both flags attribute
// the record to the agent harness, while neither keeps today's human write. A
// single flag is a usage error rather than a guess, so a typo cannot silently
// produce a human or a half-attributed record.
//
// The returned provenance is not normalized; the app fills the default trust
// (verified) on write. quarantine follows security.quarantine_agent: an agent
// write stays unreviewed when the owner quarantines agent content.
func agentProvenanceFromFlags(session, harness string, quarantine bool) (domain.Provenance, bool, error) {
	session = strings.TrimSpace(session)
	harness = strings.TrimSpace(harness)
	if session == "" && harness == "" {
		return domain.Provenance{}, false, nil
	}
	if session == "" || harness == "" {
		return domain.Provenance{}, false, errors.New("pass both --session and --harness")
	}
	return domain.Provenance{
		Origin: domain.OriginAgent, Reviewed: !quarantine, Session: session, Harness: harness,
	}, true, nil
}
