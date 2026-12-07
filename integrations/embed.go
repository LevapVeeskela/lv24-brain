// Package integrations holds agent integration templates that ship inside the
// brain binary.
package integrations

import _ "embed"

// BrainHandoffPlugin is the OpenCode session plugin template. It contains the
// __BRAIN_BIN__, __BRAIN_CONFIG__ and __BRAIN_HOOK_EVENTS__ placeholders, which
// "brain agents sync --hooks" replaces with the running binary, the loaded
// config path and the enabled hook events.
//
//go:embed opencode/brain-handoff.js
var BrainHandoffPlugin string
