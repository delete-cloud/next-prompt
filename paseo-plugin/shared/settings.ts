import { defineRpc } from "@getpaseo/plugin";
import { z } from "zod";

export const PROVIDER_IDS = [
  "deepseek",
  "magpie",
  "openai",
  "anthropic",
  "openrouter",
  "google",
  "moonshot",
  "zai",
  "ollama",
  "custom",
] as const;

export type ProviderId = (typeof PROVIDER_IDS)[number];

export const PROTOCOL_IDS = ["chat", "messages", "responses", "gemini"] as const;
export type ProtocolId = (typeof PROTOCOL_IDS)[number];

export const CLAUDE_NATIVE_POLICIES = ["default", "override", "shadow", "respect"] as const;
export type ClaudeNativePolicy = (typeof CLAUDE_NATIVE_POLICIES)[number];

export interface ProviderPreset {
  readonly id: ProviderId;
  readonly label: string;
  readonly suggestedModel: string;
  readonly needsApiKey: boolean;
}

export const PROVIDER_PRESETS: readonly ProviderPreset[] = [
  { id: "deepseek", label: "DeepSeek", suggestedModel: "deepseek-chat", needsApiKey: true },
  { id: "magpie", label: "Magpie (local)", suggestedModel: "deepseek/deepseek-flash:nothink", needsApiKey: false },
  { id: "openai", label: "OpenAI", suggestedModel: "gpt-4o-mini", needsApiKey: true },
  { id: "anthropic", label: "Anthropic", suggestedModel: "claude-haiku-4-5", needsApiKey: true },
  { id: "openrouter", label: "OpenRouter", suggestedModel: "openai/gpt-4o-mini", needsApiKey: true },
  { id: "google", label: "Google Gemini", suggestedModel: "gemini-2.5-flash", needsApiKey: true },
  { id: "moonshot", label: "Moonshot (Kimi)", suggestedModel: "kimi-k2.5", needsApiKey: true },
  { id: "zai", label: "Z.ai (GLM)", suggestedModel: "glm-4.5-flash", needsApiKey: true },
  { id: "ollama", label: "Ollama (local)", suggestedModel: "qwen2.5:7b", needsApiKey: false },
  { id: "custom", label: "Custom endpoint", suggestedModel: "gpt-4o-mini", needsApiKey: false },
] as const;

export const ProviderStatusSchema = z.object({
  id: z.string(),
  protocol: z.string(),
  default_protocol: z.string(),
  saved_protocol: z.string(),
  default_base_url: z.string(),
  saved_base_url: z.string(),
  effective_base_url: z.string(),
  key_source: z.string(),
  has_saved_key: z.boolean(),
  dual_auth: z.boolean(),
  api_key_envs: z.array(z.string()),
});
export type ProviderStatus = z.infer<typeof ProviderStatusSchema>;

export const CoreStatusSchema = z.object({
  version: z.string(),
  data_dir: z.string(),
  enabled: z.boolean(),
  paused: z.boolean(),
  pause_via_file: z.boolean(),
  pause_env: z.string(),
  configured: z.boolean(),
  config_error: z.string(),
  models: z.array(z.string()),
  models_env: z.string().optional(),
  active_provider: z.string(),
  providers: z.array(ProviderStatusSchema),
  native_claude: z.string(),
  native_claude_origin: z.string(),
  cache_24h: z
    .object({
      hit_rate: z.number(),
      summary: z.string(),
    })
    .optional(),
  runtime_status: z.string().optional(),
  herdr_status: z.string().optional(),
  alma_status: z.string().optional(),
});
export type CoreStatus = z.infer<typeof CoreStatusSchema>;

export const SettingsSnapshotSchema = z.object({
  cliState: z.enum(["ready", "missing", "outdated", "error"]),
  version: z.string(),
  error: z.string(),
  status: CoreStatusSchema.nullable(),
});
export type SettingsSnapshot = z.infer<typeof SettingsSnapshotSchema>;

export const settingsGet = defineRpc({
  name: "next-prompt.settings.get",
  input: z.object({}),
  output: SettingsSnapshotSchema,
});

export const settingsToggle = defineRpc({
  name: "next-prompt.settings.toggle",
  input: z.object({ enabled: z.boolean() }),
  output: z.object({
    ok: z.boolean(),
    message: z.string(),
    settings: SettingsSnapshotSchema,
  }),
});

export const settingsSave = defineRpc({
  name: "next-prompt.settings.save",
  input: z.object({
    provider: z.enum(PROVIDER_IDS),
    model: z.string(),
    baseUrl: z.string().optional(),
    protocol: z.enum(PROTOCOL_IDS).optional(),
    apiKey: z.string().optional(),
    clearApiKey: z.boolean().optional(),
    dualAuth: z.boolean().optional(),
    skipProbe: z.boolean().optional(),
  }),
  output: z.object({
    ok: z.boolean(),
    message: z.string(),
    settings: SettingsSnapshotSchema,
  }),
});

export const settingsProbe = defineRpc({
  name: "next-prompt.settings.probe",
  input: z.object({ model: z.string().optional() }),
  output: z.object({
    ok: z.boolean(),
    output: z.string(),
  }),
});

export const settingsNativeClaude = defineRpc({
  name: "next-prompt.settings.native_claude",
  input: z.object({ policy: z.enum(CLAUDE_NATIVE_POLICIES) }),
  output: z.object({
    ok: z.boolean(),
    message: z.string(),
    settings: SettingsSnapshotSchema,
  }),
});

export const ModelChoiceSchema = z.object({
  id: z.string(),
  display_id: z.string(),
  display_name: z.string(),
  role: z.string().optional(),
  redacted: z.boolean().optional(),
});
export type ModelChoice = z.infer<typeof ModelChoiceSchema>;

export const settingsListModels = defineRpc({
  name: "next-prompt.settings.list_models",
  input: z.object({ provider: z.enum(PROVIDER_IDS) }),
  output: z.object({
    ok: z.boolean(),
    error: z.string(),
    models: z.array(ModelChoiceSchema),
  }),
});

export const UpdateStatusSchema = z.enum(["up_to_date", "update_available", "dev_build", "ahead"]);
export type UpdateStatus = z.infer<typeof UpdateStatusSchema>;

export const InstallOriginSchema = z.enum(["homebrew", "go-install", "standalone"]);
export type InstallOrigin = z.infer<typeof InstallOriginSchema>;

export const UpdateCheckInfoSchema = z.object({
  current: z.string(),
  current_raw: z.string(),
  latest: z.string(),
  status: UpdateStatusSchema,
  install_origin: InstallOriginSchema,
  can_self_update: z.boolean(),
  upgrade_command: z.string(),
  release_url: z.string(),
  runtime_status: z.string().optional(),
  herdr_status: z.string().optional(),
  alma_status: z.string().optional(),
});
export type UpdateCheckInfo = z.infer<typeof UpdateCheckInfoSchema>;

export const UpdateApplyInfoSchema = z.object({
  updated: z.boolean(),
  previous: z.string(),
  current: z.string(),
  install_origin: InstallOriginSchema,
  executable_path: z.string().optional(),
  refresh_output: z.string().optional(),
  restart_note: z.string().optional(),
});
export type UpdateApplyInfo = z.infer<typeof UpdateApplyInfoSchema>;

export const settingsCheckUpdate = defineRpc({
  name: "next-prompt.settings.check_update",
  input: z.object({}),
  output: z.object({
    ok: z.boolean(),
    error: z.string(),
    update: UpdateCheckInfoSchema.nullable(),
  }),
});

export const settingsApplyUpdate = defineRpc({
  name: "next-prompt.settings.apply_update",
  input: z.object({}),
  output: z.object({
    ok: z.boolean(),
    message: z.string(),
    result: UpdateApplyInfoSchema.nullable(),
    settings: SettingsSnapshotSchema,
  }),
});

export const settingsRefreshIntegrations = defineRpc({
  name: "next-prompt.settings.refresh_integrations",
  input: z.object({}),
  output: z.object({
    ok: z.boolean(),
    message: z.string(),
    settings: SettingsSnapshotSchema,
  }),
});
