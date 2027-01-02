import assert from "node:assert/strict";
import test from "node:test";
import { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { autoDraftFromSettings, autoDraftWarnings, autoHarnessValue, buildAutoSavePayload, isAutoDraftDirty, parseAutoHarnessValue } from "./settings.js";

const sampleSettings = () => ({
  enabled: true,
  router: "auto",
  modes: [
    {
      mode: "auto",
      kind: "triage",
      description: "Classify requests.",
      overridden: false,
      stages: [
        { stage: "triage", role: "triage", agent_name: "classify", default_harness: "omp", default_transport: "", default_model: "openai-codex/gpt-6-luna", default_effort: "", harness: "omp", transport: "", model: "openai-codex/gpt-6-luna", effort: "", overridden: false },
      ],
    },
    {
      mode: "standard",
      kind: "execution",
      description: "Standard tier.",
      overridden: false,
      stages: [
        { stage: "tests-first", role: "test_author", agent_name: "test-author-helium", default_harness: "agy", default_transport: "", default_model: "gemini-helium-high", default_effort: "", harness: "agy", transport: "", model: "gemini-helium-high", effort: "", overridden: false },
        { stage: "implement", role: "builder", agent_name: "implement-claude-sonnet", default_harness: "claude", default_transport: "vm", default_model: "sonnet", default_effort: "", default_command: "claude-cloud-stage.sh", harness: "claude", transport: "vm", model: "sonnet", effort: "", overridden: false },
        { stage: "review", role: "reviewer", agent_name: "review-omp-sol", default_harness: "omp", default_transport: "", default_model: "openai-codex/gpt-6.2-sol", default_effort: "", default_command: "omp-sol.sh", harness: "omp", transport: "", model: "openai-codex/gpt-6.2-sol", effort: "", overridden: false },
      ],
    },
  ],
  options: {
    harnesses: [
      { value: "claude:vm", label: "Claude Code (VM)", harness: "claude", transport: "vm" },
      { value: "claude:local", label: "Claude Code (Local)", harness: "claude", transport: "local" },
      { value: "agy", label: "Antigravity (agy)", harness: "agy" },
      { value: "omp", label: "Oh My Pi (omp)", harness: "omp" },
      { value: "codex", label: "Codex (codex)", harness: "codex" },
      { value: "pi", label: "Pi (pi)", harness: "pi" },
    ],
    models: {
      claude: ["haiku", "sonnet", "opus", "fable"],
      agy: ["gemini-helium-high", "gemini-4-neon-high"],
      omp: ["openai-codex/gpt-6-luna", "openai-codex/gpt-6.1-terra", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6.3-astra"],
      codex: ["gpt-5-codex", "gpt-5"],
      pi: ["openai-codex/gpt-6-luna"],
    },
    efforts: [
      { value: "", label: "Default" },
      { value: "low", label: "Low" },
      { value: "medium", label: "Medium" },
      { value: "high", label: "High" },
      { value: "max", label: "Max" },
    ],
  },
  warnings: [],
});

test("auto settings helpers parse harness/transport, detect dirty state, and warn on shared provider", () => {
  assert.equal(autoHarnessValue("claude", "vm"), "claude:vm");
  assert.equal(autoHarnessValue("claude", "local"), "claude:local");
  assert.deepEqual(parseAutoHarnessValue("claude:vm"), { harness: "claude", transport: "vm" });
  assert.deepEqual(parseAutoHarnessValue("codex"), { harness: "codex", transport: "" });

  const settings = sampleSettings();
  const draft = autoDraftFromSettings(settings);
  assert.equal(isAutoDraftDirty(settings, draft), false);
  assert.equal(autoDraftWarnings(settings, draft).length, 0);

  draft["standard\u0000review"] = { harness: "claude", transport: "local", model: "haiku", effort: "low" };
  assert.equal(isAutoDraftDirty(settings, draft), true);
  const warnings = autoDraftWarnings(settings, draft);
  assert.equal(warnings.length, 1);
  assert.equal(warnings[0].provider, "anthropic");
  assert.match(warnings[0].message, /Anthropic/);

  const payload = buildAutoSavePayload(settings, draft, "standard");
  assert.equal(payload.mode, "standard");
  assert.equal(payload.overrides.length, 3);
  assert.equal(payload.overrides[2].transport, "local");
  assert.equal(payload.overrides[2].effort, "low");
});

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

test("Settings -> Auto modes renders dropdowns, warns on same provider, saves, and resets", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/settings/auto" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }

  let current = sampleSettings();
  const requests = [];
  const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });
  globalThis.fetch = async (url, options = {}) => {
    requests.push({ url, method: options.method || "GET", body: options.body ? JSON.parse(options.body) : null });
    if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: [], token_signin_enabled: true });
    if (url === "/api/v1/me") return reply(200, { auth_method: "token", role: "admin", version: "v1.0.0", token_name: "alice" });
    if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
    if (url === "/api/v1/settings/auto" && (!options.method || options.method === "GET")) return reply(200, current);
    if (url === "/api/v1/settings/auto" && options.method === "PUT") {
      const payload = JSON.parse(options.body);
      current = sampleSettings();
      current.modes[1].overridden = true;
      current.modes[1].stages[2].harness = "claude";
      current.modes[1].stages[2].transport = "local";
      current.modes[1].stages[2].model = "haiku";
      current.modes[1].stages[2].effort = "low";
      current.modes[1].stages[2].overridden = true;
      current.warnings = [{ mode: "standard", provider: "anthropic", stages: ["implement (builder)", "review (reviewer)"], message: "standard: implement (builder), review (reviewer) all use Anthropic; distinct providers are recommended." }];
      assert.ok(Array.isArray(payload.overrides));
      return reply(200, current);
    }
    if (url.startsWith("/api/v1/settings/auto") && options.method === "DELETE") {
      current = sampleSettings();
      return reply(200, current);
    }
    return reply(404, { error: `unexpected ${url}` });
  };

  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom" });
  let root;
  context.after(async () => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    await act(async () => root?.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  globalThis.IS_REACT_ACT_ENVIRONMENT = false;
  root = (await server.ssrLoadModule("/src/main.jsx")).appRoot;
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;

  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Auto modes"));
  const harnessSelect = document.getElementById("auto-standard-review-harness");
  assert.ok(harnessSelect, "expected review harness select");
  assert.deepEqual([...harnessSelect.querySelectorAll("option")].map(o => o.value), ["claude:vm", "claude:local", "agy", "omp", "codex", "pi"]);

  // Switch standard/review to Claude Code (Local) -> shows live non-blocking warning banner and enables Save.
  await act(async () => {
    harnessSelect.value = "claude:local";
    harnessSelect.dispatchEvent(new dom.window.Event("change", { bubbles: true }));
  });
  await eventually(() => assert.match(document.querySelector(".auto-warning-banner")?.textContent || "", /Anthropic/));

  const saveBtn = [...document.querySelectorAll("button")].find(b => b.textContent.trim() === "Save");
  assert.ok(saveBtn && !saveBtn.disabled, "Save button must stay enabled despite non-blocking warning");
  await act(async () => { saveBtn.click(); });
  await eventually(() => assert.match(document.querySelector(".auto-save-status")?.textContent || "", /Saved/));
  assert.ok(requests.some(r => r.url === "/api/v1/settings/auto" && r.method === "PUT"));

  // Click Reset mode -> sends DELETE /api/v1/settings/auto?mode=standard
  const resetModeBtn = document.querySelector('button[aria-label="Reset standard to defaults"]');
  assert.ok(resetModeBtn && !resetModeBtn.disabled);
  await act(async () => { resetModeBtn.click(); });
  await eventually(() => assert.equal(document.querySelector(".auto-warning-banner"), null));
  assert.ok(requests.some(r => r.url === "/api/v1/settings/auto?mode=standard" && r.method === "DELETE"));
});
