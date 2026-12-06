package app

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/config"
)

// vectorsSidecarPath mirrors bootstrap.VectorsRelativePath for the doctor
// message; app does not import bootstrap.
const vectorsSidecarPath = "index/vectors.db"

// doctorEmbeddings states whether embeddings are on, where record text is
// sent (scheme and host only), whether the credential resolves (never its
// value) and what the sidecar holds. It makes no network call.
func (a *App) doctorEmbeddings(ctx context.Context) DoctorCheck {
	cfg := a.cfg.Embeddings
	check := DoctorCheck{Name: "embeddings", Status: doctorOK}
	if !cfg.Enabled {
		check.Message = "off: no record text is sent and " + vectorsSidecarPath + " is not used"
		if a.sidecarExists() {
			check.Message += " (a sidecar file from an earlier run is still present; it can be deleted)"
		}
		return check
	}
	if a.cfg.Mode == config.ModeServer {
		check.Status = doctorWarn
		check.Message = "enabled but ignored: the embedding sidecar is local-only and not used in server mode"
		return check
	}
	parts := []string{a.embeddingsTarget(cfg)}
	if cfg.IsRemote() {
		check.Status = doctorWarn
	}
	credential, ok := a.embeddingsCredential(ctx, cfg)
	parts = append(parts, credential)
	if !ok {
		check.Status = doctorFail
	}
	parts = append(parts, a.embeddingsSidecar(ctx))
	check.Message = strings.Join(parts, "; ")
	return check
}

// embeddingsTarget names scheme, host and model; never the path or a query.
func (a *App) embeddingsTarget(cfg config.EmbeddingsConfig) string {
	parsed, err := url.Parse(cfg.BaseURL)
	where := "an unparsable base_url"
	if err == nil {
		where = parsed.Scheme + "://" + parsed.Host
	}
	scope := "loopback"
	if cfg.IsRemote() {
		scope = "REMOTE"
	}
	return fmt.Sprintf("record text is sent to %s (%s), model %s", where, scope, cfg.Model)
}

// embeddingsCredential reports whether the configured credential resolves.
func (a *App) embeddingsCredential(ctx context.Context, cfg config.EmbeddingsConfig) (string, bool) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		if cfg.IsRemote() {
			return "no credential configured for a remote endpoint (set api_key: $keychain)", false
		}
		return "no credential configured", true
	}
	if a.deps.Secrets == nil {
		return "credential " + config.EmbeddingsAPIKeySecret + " cannot be checked (no secret store)", false
	}
	value, err := a.deps.Secrets.Get(ctx, config.EmbeddingsAPIKeySecret)
	if err != nil || value == "" {
		return "credential " + config.EmbeddingsAPIKeySecret + " is missing", false
	}
	return "credential " + config.EmbeddingsAPIKeySecret + " resolves", true
}

// embeddingsSidecar summarises the sidecar: vectors per origin, and the
// pending count when the active space is known without a probe.
func (a *App) embeddingsSidecar(ctx context.Context) string {
	store := a.deps.Vectors.Store
	if store == nil || !a.sidecarExists() {
		return "sidecar not created yet (run brain index --vectors)"
	}
	stats, err := store.Stats(ctx)
	if err != nil {
		return "sidecar unreadable; it is rebuilt by brain index --vectors"
	}
	counts := map[string]int{}
	for _, entry := range stats {
		for origin, n := range entry.ByOrigin {
			counts[origin] += n
		}
	}
	origins := make([]string, 0, len(counts))
	for origin, n := range counts {
		origins = append(origins, fmt.Sprintf("%s=%d", origin, n))
	}
	sort.Strings(origins)
	summary := fmt.Sprintf("sidecar holds %d space(s)", len(stats))
	if len(origins) > 0 {
		summary += ", vectors " + strings.Join(origins, " ")
	}
	if space := a.knownVectorSpace(ctx); !space.IsZero() && a.deps.Store != nil {
		if candidates, err := a.vectorCandidates(ctx); err == nil {
			if missing, err := store.Missing(ctx, space, vectorKeys(candidates)); err == nil {
				summary += fmt.Sprintf(", %d pending", len(missing))
			}
		}
	}
	return summary
}

func (a *App) sidecarExists() bool {
	if strings.TrimSpace(a.cfg.DataDir) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(a.cfg.DataDir, filepath.FromSlash(vectorsSidecarPath)))
	return err == nil
}
