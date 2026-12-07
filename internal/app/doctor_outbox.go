package app

import (
	"fmt"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// outboxDoctorMaxAge is the age of the oldest queued write past which the
// doctor warns: a session-start replay should have sent it long before.
const outboxDoctorMaxAge = 24 * time.Hour

// OutboxStatus summarizes the server-mode outbox without paths or bodies.
type OutboxStatus struct {
	// Pending counts this server's queued writes; OtherServer the entries of
	// another server_url; Corrupt the files that are not valid entries.
	Pending     int
	OtherServer int
	Corrupt     int
	// OldestAge is the age of this server's oldest queued write; HeadError is
	// the failure class of the write at the head of the queue.
	OldestAge time.Duration
	HeadError string
}

// OutboxStatus reads the queue. It reports domain.ErrUnsupported outside
// server mode.
func (a *App) OutboxStatus() (OutboxStatus, error) {
	if err := a.requireOutbox(); err != nil {
		return OutboxStatus{}, err
	}
	entries, problems, err := a.deps.Outbox.Queue.List()
	if err != nil {
		return OutboxStatus{}, err
	}
	status := OutboxStatus{Corrupt: len(problems)}
	server := a.deps.Outbox.Sender.OutboxServer()
	for _, entry := range entries {
		if entry.Server != server {
			status.OtherServer++
			continue
		}
		if status.Pending == 0 {
			status.OldestAge = max(a.now().Sub(entry.CreatedAt), 0)
			status.HeadError = entry.LastError
		}
		status.Pending++
	}
	return status, nil
}

// doctorOutbox reports the server-mode outbox: warn when the head of the
// queue needs a login, or a write has waited longer than a day.
func (a *App) doctorOutbox() DoctorCheck {
	check := DoctorCheck{Name: "outbox", Status: doctorOK}
	if !a.OutboxEnabled() {
		check.Message = "no outbox configured"
		return check
	}
	status, err := a.OutboxStatus()
	if err != nil {
		check.Status, check.Message = doctorWarn, "cannot read the outbox: "+err.Error()
		return check
	}
	check.Message = outboxDoctorMessage(status)
	switch {
	case status.HeadError == ports.OutboxClassAuth:
		check.Status, check.Code = doctorWarn, "outbox-auth"
		check.Message += "; run brain login, then brain sync --outbox"
	case status.Pending > 0 && status.OldestAge > outboxDoctorMaxAge:
		check.Status, check.Code = doctorWarn, "outbox-stale"
		check.Message += "; run brain sync --outbox"
	case status.Corrupt > 0:
		check.Status, check.Code = doctorWarn, "outbox-corrupt"
	}
	return check
}

func outboxDoctorMessage(status OutboxStatus) string {
	if status.Pending == 0 && status.OtherServer == 0 && status.Corrupt == 0 {
		return "empty"
	}
	message := fmt.Sprintf("%d queued writes", status.Pending)
	if status.Pending > 0 {
		message += fmt.Sprintf(", oldest %s", status.OldestAge.Round(time.Minute))
		if status.HeadError != "" {
			message += fmt.Sprintf(", head last failed: %s (%s)", status.HeadError, OutboxFailureReason(status.HeadError))
		}
	}
	if status.OtherServer > 0 {
		message += fmt.Sprintf(", %d for another server_url", status.OtherServer)
	}
	if status.Corrupt > 0 {
		message += fmt.Sprintf(", %d corrupt files", status.Corrupt)
	}
	return message
}
