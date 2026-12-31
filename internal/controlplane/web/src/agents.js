// The harnesses Machinist runs, by the name an agent file gives.
const harnesses = { claude: "Claude Code", codex: "Codex", agy: "Antigravity", pi: "Pi" };

export function harnessLabel(harness = "") {
  return harnesses[harness] || harness;
}

// harnessList names harnesses for a sentence: "Codex", "Antigravity and Codex".
export function harnessList(names = []) {
  const labels = names.map(harnessLabel);
  if (labels.length < 2) return labels.join("");
  return `${labels.slice(0, -1).join(", ")} and ${labels.at(-1)}`;
}

// labelList names host labels for a sentence: "label macos", "labels arm64 and macos".
export function labelList(labels = []) {
  if (!labels.length) return "";
  const joined = labels.length < 2 ? labels[0] : `${labels.slice(0, -1).join(", ")} and ${labels.at(-1)}`;
  return `${labels.length === 1 ? "label" : "labels"} ${joined}`;
}

// waitingForRunner says what a queued job waits for: any runner, or one with
// the harnesses and/or host labels no online runner has.
export function waitingForRunner(harnesses = [], labels = []) {
  const parts = [];
  if (harnesses.length) parts.push(harnessList(harnesses));
  if (labels.length) parts.push(labelList(labels));
  return parts.length ? `Waiting for a runner with ${parts.join(" and ")}` : "Waiting for a runner";
}

// agentSummary says what runs an agent: its model, or "default model" when
// neither the agent, the harness nor its settings name one.
export function agentSummary(agent) {
  return agent.model || "default model";
}

// runsOn names the program that runs an agent: the command its file sets, such
// as omp-astra.sh, else its harness.
export function runsOn(agent) {
  return agent.command ? agent.command.split("/").pop() : harnessLabel(agent.harness);
}

// modelNote says where an agent's model came from, when the harness named it
// or its settings file did.
function modelNote(agent) {
  if (agent.model_source === "reported") return `. Model reported by ${runsOn(agent)}`;
  if (agent.model_source === "settings") return `. Model read from the ${harnessLabel(agent.harness)} settings file, not reported by its output`;
  return "";
}

// agentTitle is the full description, for a tooltip or a screen reader.
export function agentTitle(agent) {
  return `Agent ${agent.name}, on ${runsOn(agent)}, ${agent.model ? `model ${agent.model}` : "default model"}${modelNote(agent)}`;
}

// pipelineAgents lists each agent a pipeline runs once, in the order its steps
// first run them.
export function pipelineAgents(pipeline) {
  const seen = new Map();
  for (const step of pipeline?.steps || []) {
    for (const agent of step.agents || []) {
      const key = `${agent.name}\u0000${agent.harness}\u0000${agent.model || ""}`;
      if (!seen.has(key)) seen.set(key, agent);
    }
  }
  return [...seen.values()];
}
