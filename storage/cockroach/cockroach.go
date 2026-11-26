package cockroach

import "embed"

//go:embed migrations/*.sql
var EmbedFS embed.FS
