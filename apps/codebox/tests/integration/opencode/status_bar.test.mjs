import assert from "node:assert/strict";
import test from "node:test";
import {
  buildGauge,
  buildStatusLines,
  estimateTokens,
  formatCompactCount,
  formatTokens,
  renderPlainLines,
  resolveFolderName,
  resolveProviderDisplayName,
  shortModelName,
  summarizePiBranch,
} from "../../../assets/status-core.ts";

test("OpenAI-compatible provider renders universal 2-line layout with thinking level", () => {
  const lines = buildStatusLines({
    providerID: "openai-compatible",
    providerName: "OpenAI Compatible",
    baseURL: "https://api.openai.com/v1",
    modelDisplayID: "gpt-oss-120b",
    apiModelID: "openai/gpt-oss-120b",
    thinkingLevel: "medium",
    cwd: "/workspace",
    gitBranch: "main",
    contextWindow: 131_072,
    lastContextTokens: 40_632, // 31%
    sessionInputTokens: 400_000,
    sessionOutputTokens: 81_000,
    config: { projectName: "mon-projet" },
  });

  const plain = renderPlainLines(lines);
  assert.equal(plain.length, 2);
  assert.equal(plain[0], "OpenAI Compatible · gpt-oss-120b · medium │ mon-projet (main)");
  assert.equal(plain[1], "Contexte ███░░░░░░░ 31% │ Session 481k tok");
});

test("Mistral provider renders 2 lines cleanly", () => {
  const lines = buildStatusLines({
    providerID: "mistral",
    providerName: "Mistral AI",
    baseURL: "https://api.mistral.ai/v1",
    modelDisplayID: "mistral-large-latest",
    apiModelID: "mistral-large-latest",
    cwd: "/workspace",
    gitBranch: "main",
    contextWindow: 128_000,
    lastContextTokens: 39_680, // 31%
    sessionInputTokens: 400_000,
    sessionOutputTokens: 81_000,
    config: { projectName: "mon-projet" },
  });

  const plain = renderPlainLines(lines);
  assert.equal(plain.length, 2);
  assert.equal(plain[0], "Mistral AI · mistral-large-latest │ mon-projet (main)");
  assert.equal(plain[1], "Contexte ███░░░░░░░ 31% │ Session 481k tok");
});

test("Thinking level is hidden when unset, off, none, or default", () => {
  for (const level of [undefined, "", "off", "none", "default"]) {
    const plain = renderPlainLines(
      buildStatusLines({
        providerID: "openai-compatible",
        modelDisplayID: "deepseek-v4-flash",
        thinkingLevel: level,
        cwd: "/home/user/demo",
        gitBranch: null,
        contextWindow: 131_072,
        lastContextTokens: 0,
        sessionInputTokens: 0,
        sessionOutputTokens: 0,
      }),
    );
    assert.equal(plain[0], "OpenAI Compatible · deepseek-v4-flash │ demo");
  }
});

test("Running indicator and missing context window render cleanly", () => {
  const plain = renderPlainLines(
    buildStatusLines({
      providerID: "local",
      modelDisplayID: "qwen2.5:3b",
      cwd: "/workspace",
      gitBranch: "feat/x",
      running: true,
      contextWindow: 0,
      lastContextTokens: 0,
      sessionInputTokens: 10_000,
      sessionOutputTokens: 2_000,
      config: { projectName: "mon-projet" },
    }),
  );
  assert.equal(plain.length, 2);
  assert.equal(plain[0], "⋯ Serveur local · qwen2.5:3b │ mon-projet (feat/x)");
  assert.equal(plain[1], "Session 12k tok");
});

test("Gauge thresholds: normal < 70%, orange (warning) at 70%, red (error) at 90% and limit=0", () => {
  assert.equal(buildGauge(69, 100).severity, "normal");
  assert.equal(buildGauge(70, 100).severity, "warning");
  assert.equal(buildGauge(89, 100).severity, "warning");
  assert.equal(buildGauge(90, 100).severity, "error");
  assert.equal(buildGauge(120, 100).severity, "error");
  assert.equal(buildGauge(0, 0).severity, "error");
  assert.equal(buildGauge(0, 0).barFilled, "██████████");
});

test("Helper formatting, folder resolution, and provider display names", () => {
  assert.equal(shortModelName("openai/gpt-oss-120b"), "gpt-oss-120b");
  assert.equal(shortModelName("mistral-large-latest"), "mistral-large-latest");
  assert.equal(shortModelName(""), "aucun modèle");
  assert.equal(formatTokens(481_000), "481k");
  assert.equal(formatTokens(1_250_000), "1,3M");
  assert.equal(formatCompactCount(5), "5");
  assert.equal(formatCompactCount(500), "500");
  assert.equal(formatCompactCount(1_000), "1k");
  assert.equal(formatCompactCount(1_500), "1,5k");
  assert.equal(formatCompactCount(10_000), "10k");
  assert.equal(formatCompactCount(999_500), "1M");
  assert.equal(formatCompactCount(1_000_000), "1M");
  assert.equal(formatCompactCount(1_500_000), "1,5M");
  assert.equal(estimateTokens("12345678"), 2);
  assert.equal(resolveFolderName("/workspace", "mon-projet"), "mon-projet");
  assert.equal(resolveFolderName("/Volumes/My Shared Files/workspace", "mon-projet"), "mon-projet");
  assert.equal(resolveFolderName("/workspace/apps/web", "mon-projet"), "web");
  assert.equal(resolveProviderDisplayName("openai-compatible"), "OpenAI Compatible");
  assert.equal(resolveProviderDisplayName("openai-compatible", undefined, { "openai-compatible": "Scaleway" }), "Scaleway");
  assert.equal(resolveProviderDisplayName("mistral"), "Mistral AI");
  assert.equal(resolveProviderDisplayName("local"), "Serveur local");
});

test("summarizePiBranch reconstructs resumed sessions and resets to zero for empty sessions", () => {
  assert.deepEqual(summarizePiBranch([]), {
    lastContextTokens: 0,
    sessionInputTokens: 0,
    sessionOutputTokens: 0,
  });

  const reported = summarizePiBranch([
    { type: "message", message: { role: "user", content: "hello" } },
    {
      type: "message",
      message: {
        role: "assistant",
        content: "world",
        usage: { input: 1_200, output: 300, cacheRead: 100, cacheWrite: 50 },
      },
    },
    { type: "message", message: { role: "user", content: "follow up" } },
    {
      type: "message",
      message: {
        role: "assistant",
        content: "done",
        usage: { input: 2_000, output: 400 },
      },
    },
  ]);
  assert.deepEqual(reported, {
    lastContextTokens: 2_000,
    sessionInputTokens: 3_350,
    sessionOutputTokens: 700,
  });

  // Resumed branch where provider returns prompt_tokens=0 -> estimates from message content.
  const estimated = summarizePiBranch([
    { type: "message", message: { role: "user", content: "a".repeat(400) } },
    { type: "message", message: { role: "assistant", content: "b".repeat(200), usage: { input: 0, output: 0 } } },
  ]);
  assert.equal(estimated.lastContextTokens, 100);
  assert.equal(estimated.sessionInputTokens, 100);
  assert.equal(estimated.sessionOutputTokens, 50);
});
