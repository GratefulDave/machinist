import test from "node:test";
import assert from "node:assert/strict";
import { agentHarness, agentSummary, agentTitle, harnessLabel, runsOn, harnessList, labelList, pipelineAgents, waitingForRunner } from "./agents.js";

test("an agent is summed up by its model, or its harness's default", () => {
  assert.equal(agentSummary({ name: "review", harness: "agy", model: "gemini-4-neon-high" }), "gemini-4-neon-high");
  assert.equal(agentSummary({ name: "implement", harness: "claude" }), "default model");
  assert.equal(harnessLabel("mystery"), "mystery");
  assert.equal(agentTitle({ name: "review", harness: "codex" }), "Agent review, on Codex, default model");
});

test("a pi agent that runs omp is Oh My Pi, with its profile until a model is reported", () => {
  // harness and command as the factory's agent files have them.
  for (const [command, profile] of [["omp-astra.sh", "openai-astra"], ["omp-sol.sh", "openai-sol"], ["omp-terra.sh", "openai-terra"], ["omp-luna.sh", "openai-luna"], ["omp-fable.sh", "fable"], ["omp-grok.sh", "grok"], ["omp-deepseek.sh", "deepseek"]]) {
    const agent = { name: "implement", harness: "pi", command };
    assert.equal(agentHarness(agent), "Oh My Pi");
    assert.equal(runsOn(agent), "Oh My Pi");
    assert.equal(agentSummary(agent), profile);
    assert.equal(agentTitle(agent), `Agent implement, on Oh My Pi, profile ${profile}`);
    assert.equal(agentSummary({ ...agent, model: "openai-codex/gpt-6.2-sol" }), "openai-codex/gpt-6.2-sol");
  }
  const plainOmp = { name: "review", harness: "pi", command: "omp-default.sh" };
  assert.equal(agentSummary(plainOmp), "");
  assert.equal(runsOn(plainOmp), "Oh My Pi");
  const pi = { name: "review", harness: "pi" };
  assert.equal(agentHarness(pi), "Pi");
  assert.equal(agentSummary(pi), "default model");
  assert.equal(runsOn({ name: "implement", harness: "agy", command: "agy-orch-neon-hydrogen.sh" }), "agy-orch-neon-hydrogen.sh");
});

test("the native omp harness is Oh My Pi with or without a wrapper command", () => {
  const bare = { name: "implement", harness: "omp" };
  assert.equal(agentHarness(bare), "Oh My Pi");
  assert.equal(runsOn(bare), "Oh My Pi");
  assert.equal(agentSummary(bare), "default model");
  assert.equal(agentTitle(bare), "Agent implement, on Oh My Pi, default model");

  const withProfile = { name: "review", harness: "omp", command: "omp-astra.sh" };
  assert.equal(agentHarness(withProfile), "Oh My Pi");
  assert.equal(runsOn(withProfile), "Oh My Pi");
  assert.equal(agentSummary(withProfile), "openai-astra");
  assert.equal(agentTitle(withProfile), "Agent review, on Oh My Pi, profile openai-astra");
  assert.equal(agentSummary({ ...withProfile, model: "openai-codex/gpt-6.3-astra" }), "openai-codex/gpt-6.3-astra");

  const defaultCmd = { name: "review", harness: "omp", command: "omp-default.sh" };
  assert.equal(agentSummary(defaultCmd), "");
  assert.equal(runsOn(defaultCmd), "Oh My Pi");

  const customCmd = { name: "review", harness: "omp", command: "/opt/bin/my-omp-wrapper.sh" };
  assert.equal(runsOn(customCmd), "my-omp-wrapper.sh");
  assert.equal(agentSummary(customCmd), "default model");
});

test("a pipeline's agents are listed once each, in the order steps run them", () => {
  const review = { name: "review", harness: "agy", model: "gemini-4-neon-high" };
  const revise = { name: "revise", harness: "claude" };
  const pipeline = { steps: [{ name: "checkout", agents: [] }, { name: "review", agents: [review] }, { name: "revise", agents: [revise, review] }] };
  assert.deepEqual(pipelineAgents(pipeline), [review, revise]);
  assert.deepEqual(pipelineAgents(undefined), []);
});

test("a queued job says which harnesses and labels it waits for", () => {
  assert.equal(harnessList([]), "");
  assert.equal(harnessList(["codex"]), "Codex");
  assert.equal(harnessList(["agy", "claude", "codex"]), "Antigravity, Claude Code and Codex");
  assert.equal(labelList([]), "");
  assert.equal(labelList(["macos"]), "label macos");
  assert.equal(labelList(["arm64", "gpu", "macos"]), "labels arm64, gpu and macos");
  assert.equal(waitingForRunner(), "Waiting for a runner");
  assert.equal(waitingForRunner(["codex"]), "Waiting for a runner with Codex");
  assert.equal(waitingForRunner([], ["macos"]), "Waiting for a runner with label macos");
  assert.equal(waitingForRunner(["codex"], ["arm64", "macos"]), "Waiting for a runner with Codex and labels arm64 and macos");
});
