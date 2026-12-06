/**
 * Shared status bar logic for OpenCode and Pi inside codebox (#318).
 *
 * Pure TypeScript (strip-types compatible: runs natively under Node 22+, Bun
 * in OpenCode v2.2.5, and jiti in Pi 1.5.2 with no build step).
 */

export const GAUGE_WIDTH = 10;

export type SegmentTone = "base" | "accent" | "muted" | "mutedBar" | "success" | "warning" | "error";

export interface StatusSegment {
  readonly text: string;
  readonly tone: SegmentTone;
}

export type StatusLine = readonly StatusSegment[];

export interface StatusBarConfig {
  readonly projectName?: string;
  readonly providerNames?: Readonly<Record<string, string>>;
}

export interface StatusRenderInput {
  readonly providerID?: string;
  readonly providerName?: string;
  readonly baseURL?: string;
  readonly modelDisplayID?: string;
  readonly apiModelID?: string;
  readonly thinkingLevel?: string;
  readonly cwd: string;
  readonly gitBranch?: string | null;
  readonly running?: boolean;
  readonly contextWindow: number;
  readonly lastContextTokens: number;
  readonly sessionInputTokens: number;
  readonly sessionOutputTokens: number;
  readonly config?: StatusBarConfig;
}

export interface GaugeView {
  readonly pct: number;
  readonly barFilled: string;
  readonly barEmpty: string;
  readonly severity: "normal" | "warning" | "error";
}

const GUEST_WORKSPACE_ROOTS = new Set(["/workspace", "/Volumes/My Shared Files/workspace"]);

export function shortModelName(modelID?: string): string {
  const raw = (modelID ?? "").trim();
  if (!raw) return "aucun modèle";
  const slash = raw.lastIndexOf("/");
  if (slash >= 0 && slash < raw.length - 1) {
    return raw.slice(slash + 1);
  }
  return raw;
}

export function resolveProviderDisplayName(
  providerID?: string,
  configuredName?: string,
  providerNames?: Readonly<Record<string, string>>,
): string {
  const id = (providerID ?? "").trim();
  const lower = id.toLowerCase();
  const fromConfig = id ? providerNames?.[id] ?? providerNames?.[lower] : undefined;
  if (fromConfig && fromConfig.trim()) {
    return fromConfig.trim();
  }
  if (configuredName && configuredName.trim()) {
    return configuredName.trim();
  }
  if (lower === "openai-compatible") return "OpenAI Compatible";
  if (lower === "mistral") return "Mistral AI";
  if (lower === "local") return "Serveur local";
  return id || "Provider";
}

export function resolveFolderName(cwd: string, configuredProjectName?: string): string {
  const clean = (cwd || "").replace(/\/+$/, "") || "/";
  const project = (configuredProjectName ?? "").trim();
  if (project && GUEST_WORKSPACE_ROOTS.has(clean)) {
    return project;
  }
  const slash = clean.lastIndexOf("/");
  if (slash >= 0 && slash < clean.length - 1) {
    return clean.slice(slash + 1);
  }
  return project || clean;
}

export function normalizeThinkingLevel(level?: string): string | undefined {
  const clean = (level ?? "").trim();
  if (!clean) return undefined;
  const lower = clean.toLowerCase();
  if (lower === "off" || lower === "none" || lower === "default") return undefined;
  return clean;
}

export function estimateTokens(value: unknown): number {
  if (value === undefined || value === null) return 0;
  try {
    const serialized = typeof value === "string" ? value : JSON.stringify(value);
    if (!serialized) return 0;
    return Math.round(serialized.length / 4);
  } catch {
    return 0;
  }
}

export interface SessionTokenSummary {
  readonly lastContextTokens: number;
  readonly sessionInputTokens: number;
  readonly sessionOutputTokens: number;
}

/**
 * Reconstructs session input/output totals and latest context size from Pi's
 * active session branch entries. Keeps resumed and newly switched sessions
 * accurate without carrying stale counters across sessions.
 */
export function summarizePiBranch(entries: readonly unknown[]): SessionTokenSummary {
  let lastContextTokens = 0;
  let sessionInputTokens = 0;
  let sessionOutputTokens = 0;
  let runningEstimate = 0;

  for (const raw of entries) {
    if (!raw || typeof raw !== "object") continue;
    const entry = raw as {
      readonly type?: unknown;
      readonly message?: {
        readonly role?: unknown;
        readonly content?: unknown;
        readonly usage?: {
          readonly input?: unknown;
          readonly output?: unknown;
          readonly cacheRead?: unknown;
          readonly cacheWrite?: unknown;
        } | null;
      } | null;
    };
    if (entry.type !== "message" || !entry.message) continue;
    const msg = entry.message;
    if (msg.role === "assistant") {
      const usage = msg.usage;
      const reportedInput =
        (typeof usage?.input === "number" && Number.isFinite(usage.input) ? Math.max(0, usage.input) : 0) +
        (typeof usage?.cacheRead === "number" && Number.isFinite(usage.cacheRead) ? Math.max(0, usage.cacheRead) : 0) +
        (typeof usage?.cacheWrite === "number" && Number.isFinite(usage.cacheWrite) ? Math.max(0, usage.cacheWrite) : 0);
      const reportedOutput =
        typeof usage?.output === "number" && Number.isFinite(usage.output) ? Math.max(0, usage.output) : 0;

      const inputForTurn = reportedInput > 0 ? reportedInput : runningEstimate;
      const outputForTurn = reportedOutput > 0 ? reportedOutput : estimateTokens(msg.content);

      if (inputForTurn > 0) {
        lastContextTokens = inputForTurn;
        sessionInputTokens += inputForTurn;
      }
      sessionOutputTokens += outputForTurn;
      runningEstimate += outputForTurn;
    } else {
      runningEstimate += estimateTokens(msg.content ?? msg);
    }
  }

  return { lastContextTokens, sessionInputTokens, sessionOutputTokens };
}

export function formatTokens(n: number): string {
  const safe = Math.max(0, Math.round(n));
  if (safe >= 1_000_000) {
    return `${(safe / 1_000_000).toFixed(1).replace(".", ",")}M`;
  }
  if (safe >= 1_000) {
    return `${Math.round(safe / 1_000)}k`;
  }
  return String(safe);
}

export function formatCompactCount(n: number): string {
  const safe = Math.max(0, Math.round(n));
  if (safe >= 999_500) {
    const millions = (safe / 1_000_000).toFixed(1);
    return `${millions.endsWith(".0") ? millions.slice(0, -2) : millions.replace(".", ",")}M`;
  }
  if (safe >= 10_000) {
    return `${Math.round(safe / 1_000)}k`;
  }
  if (safe >= 1_000) {
    const thousands = (safe / 1_000).toFixed(1);
    return `${thousands.endsWith(".0") ? thousands.slice(0, -2) : thousands.replace(".", ",")}k`;
  }
  return String(safe);
}

export function buildGauge(used: number, max: number, width = GAUGE_WIDTH): GaugeView {
  let pct: number;
  if (max <= 0) {
    pct = 1;
  } else {
    pct = Math.max(0, Math.min(1, used / max));
  }
  const filled = Math.round(pct * width);
  const severity: GaugeView["severity"] = pct >= 0.9 ? "error" : pct >= 0.7 ? "warning" : "normal";
  return {
    pct,
    barFilled: "█".repeat(filled),
    barEmpty: "░".repeat(Math.max(0, width - filled)),
    severity,
  };
}

function gaugeSegments(
  label: string,
  used: number,
  max: number,
  normalTone: "success" | "accent",
  valueText: string,
): StatusSegment[] {
  const gauge = buildGauge(used, max);
  const tone: SegmentTone = gauge.severity === "normal" ? normalTone : gauge.severity;
  const out: StatusSegment[] = [];
  if (label) {
    out.push({ text: `${label} `, tone: "muted" });
  }
  if (gauge.barFilled) {
    out.push({ text: gauge.barFilled, tone });
  }
  if (gauge.barEmpty) {
    out.push({ text: gauge.barEmpty, tone: "mutedBar" });
  }
  out.push({ text: ` ${valueText}`, tone });
  return out;
}

function joinParts(parts: readonly StatusSegment[][]): StatusSegment[] {
  const out: StatusSegment[] = [];
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part || part.length === 0) continue;
    if (out.length > 0) {
      out.push({ text: " │ ", tone: "muted" });
    }
    out.push(...part);
  }
  return out;
}

/**
 * Renders the universal 2-line status bar into harness-agnostic styled segments.
 */
export function buildStatusLines(input: StatusRenderInput): StatusLine[] {
  const provider = resolveProviderDisplayName(
    input.providerID,
    input.providerName,
    input.config?.providerNames,
  );
  const model = shortModelName(input.modelDisplayID ?? input.apiModelID);
  const thinking = normalizeThinkingLevel(input.thinkingLevel);
  const folder = resolveFolderName(input.cwd, input.config?.projectName);
  const branch = (input.gitBranch ?? "").trim();

  // Line 1: Provider · model [· thinking] │ folder [(branch)]
  const line1Left: StatusSegment[] = [];
  if (input.running) {
    line1Left.push({ text: "⋯ ", tone: "accent" });
  }
  const headText = thinking ? `${provider} · ${model} · ${thinking}` : `${provider} · ${model}`;
  line1Left.push({ text: headText, tone: "accent" });

  const line1Right: StatusSegment[] = [{ text: folder, tone: "warning" }];
  if (branch) {
    line1Right.push({ text: ` (${branch})`, tone: "muted" });
  }
  const line1 = joinParts([line1Left, line1Right]);

  const contextPart: StatusSegment[] =
    input.contextWindow > 0
      ? gaugeSegments(
          "Contexte",
          input.lastContextTokens,
          input.contextWindow,
          "success",
          `${Math.min(100, Math.round((Math.max(0, input.lastContextTokens) / input.contextWindow) * 100))}%`,
        )
      : [];

  const sessionTotal = Math.max(0, input.sessionInputTokens) + Math.max(0, input.sessionOutputTokens);
  const sessionPart: StatusSegment[] = [
    { text: "Session ", tone: "muted" },
    { text: `${formatTokens(sessionTotal)} tok`, tone: "base" },
  ];

  return [line1, joinParts([contextPart, sessionPart])];
}

export function renderPlainLines(lines: readonly StatusLine[]): string[] {
  return lines.map((line) => line.map((seg) => seg.text).join(""));
}
