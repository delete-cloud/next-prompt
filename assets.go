package nextprompt

import "embed"

//go:embed t3-adapter/hook.mjs t3-adapter/patch.mjs
var T3AdapterFS embed.FS

//go:embed bin/t3-np
var T3LauncherScript []byte

//go:embed paseo-plugin/paseo-plugin.json paseo-plugin/OVERVIEW.md paseo-plugin/index.client.tsx paseo-plugin/index.server.ts paseo-plugin/server/turn.ts paseo-plugin/shared/suggestions.ts
var PaseoPluginFS embed.FS
