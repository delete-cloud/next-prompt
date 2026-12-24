package nextprompt

import "embed"

//go:embed t3-adapter/hook.mjs t3-adapter/patch.mjs
var T3AdapterFS embed.FS

//go:embed bin/np-t3
var T3LauncherScript []byte

//go:embed paseo-plugin/paseo-plugin.json paseo-plugin/OVERVIEW.md paseo-plugin/OVERVIEW.zh-CN.md paseo-plugin/index.client.tsx paseo-plugin/index.server.ts paseo-plugin/client/settings.tsx paseo-plugin/client/settings_logic.ts paseo-plugin/client/i18n.ts paseo-plugin/server/turn.ts paseo-plugin/server/settings.ts paseo-plugin/shared/suggestions.ts paseo-plugin/shared/settings.ts
var PaseoPluginFS embed.FS

//go:embed herdr-mod/mod.json herdr-mod/main.js herdr-mod/logic.js herdr-mod/OVERVIEW.md
var HerdrModFS embed.FS

// AlmaPluginFS is installed together with paseo-plugin/server/turn.ts, the wire both plugins share.
//
//go:embed alma-plugin/manifest.json alma-plugin/main.ts
var AlmaPluginFS embed.FS
