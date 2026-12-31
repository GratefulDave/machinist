// The harnesses Machinist runs, by the name an agent file gives.
const harnesses = { claude: "Claude Code", codex: "Codex", agy: "Antigravity", omp: "Oh My Pi", pi: "Pi" };

export function harnessLabel(harness = "") {
  return harnesses[harness] || harness;
}

// The profiles the factory's omp-<name>.sh commands run omp with, where they
// differ from the name. omp-default.sh sets none.
const ompProfiles = { astra: "openai-astra", sol: "openai-sol", terra: "openai-terra", luna: "openai-luna", default: "" };

function isOmpCommand(command = "") {
  return /^omp\b/.test(command.split("/").pop() || "");
}

// isOmp is whether an agent runs Oh My Pi: the omp harness, or the pi harness with an omp command.
function isOmp(agent) {
  return agent?.harness === "omp" || (agent?.harness === "pi" && isOmpCommand(agent?.command));
}

export function ompProfile(agent) {
  if (!isOmp(agent) || !isOmpCommand(agent?.command)) return "";
  const name = agent.command.split("/").pop().replace(/^omp-?|\.sh$/g, "");
  return ompProfiles[name] ?? name;
}

// agentHarness names what an agent or a stats row runs on.
export function agentHarness(agent) {
  return isOmp(agent) ? "Oh My Pi" : harnessLabel(agent.harness);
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

// agentSummary says what runs an agent: its model, else the omp profile, or
// "default model" when neither the agent, the harness nor its settings name
// one. An omp agent with no profile has nothing to add to its name.
export function agentSummary(agent) {
  return agent.model || ompProfile(agent) || (isOmp(agent) && isOmpCommand(agent?.command) ? "" : "default model");
}

// runsOn names the program that runs an agent: the command its file sets, such
// as omp-astra.sh, else its harness.
export function runsOn(agent) {
  return agent.command && !(isOmp(agent) && isOmpCommand(agent.command)) ? agent.command.split("/").pop() : agentHarness(agent);
}

// modelNote says where an agent's model came from, when the harness named it
// or its settings file did.
function modelNote(agent) {
  if (agent.model_source === "reported") return `. Model reported by ${runsOn(agent)}`;
  if (agent.model_source === "settings") return `. Model read from the ${agentHarness(agent)} settings file`;
  return "";
}

// agentTitle is the full description, for a tooltip or a screen reader.
export function agentTitle(agent) {
  const profile = ompProfile(agent);
  const model = agent.model ? `model ${agent.model}` : profile ? `profile ${profile}` : "default model";
  return `Agent ${agent.name}, on ${runsOn(agent)}, ${model}${modelNote(agent)}`;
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
