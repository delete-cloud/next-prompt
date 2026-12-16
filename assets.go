package nextprompt

import "embed"

//go:embed t3-adapter/hook.mjs t3-adapter/patch.mjs
var T3AdapterFS embed.FS

//go:embed bin/np-t3
var T3LauncherScript []byte

//go:embed paseo-plugin/paseo-plugin.json paseo-plugin/OVERVIEW.md paseo-plugin/index.client.tsx paseo-plugin/index.server.ts paseo-plugin/server/turn.ts paseo-plugin/shared/suggestions.ts
var PaseoPluginFS embed.FS

//go:embed herdr-mod/mod.json herdr-mod/main.js herdr-mod/logic.js herdr-mod/OVERVIEW.md
var HerdrModFS embed.FS
