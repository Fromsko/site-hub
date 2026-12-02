// Package assets embeds static control-plane UIs, documentation, and the
// distributable intranet Skill bundle directly into the Go binary.
//
// Design Rationale (Why):
// Embedding the control plane UI (00-index, 00-md, 00-services, admin, docs) and
// skill.zip ensures the Go server runs as a single self-contained binary on any
// intranet host without relying on external nginx containers or asset directories.
package assets

import "embed"

//go:embed ui/*.html dist/skill.zip
var FS embed.FS
