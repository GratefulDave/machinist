import React from "react";
import { HarnessMark } from "./harness-mark.jsx";
import { agentSummary, agentTitle, runsOn } from "./agents.js";

// AgentBadge names an agent and what runs it: the harness's mark, the agent's
// name and its model. Inside a step of the same name, the name is left out.
// A compact badge, inside a pipeline node, says "default" where the mark
// already names the harness.
export function AgentBadge({ agent, step = "", compact = false, showHarness = false }) {
  let modelLabel = compact ? agent.model || "default" : agentSummary(agent);
  if (showHarness || agent.command) modelLabel = [runsOn(agent), agent.model || "default"].filter(Boolean).join(" · ");
  return <span className="agent-badge" data-harness={agent.harness} title={agentTitle(agent)}>
    <HarnessMark harness={agent.harness} className="agent-badge-mark" />
    {agent.name !== step && <span className="agent-badge-name">{agent.name}</span>}
    <span className="agent-badge-model">{modelLabel}</span>
    <span className="sr-only">{agentTitle(agent)}</span>
  </span>;
}

// AgentBadges lists the agents a step runs. A step that runs none shows nothing.
export function AgentBadges({ agents = [], step = "", compact = false, showHarness = false, className = "" }) {
  if (!agents?.length) return null;
  return <span className={`agent-badges ${className}`.trim()}>{agents.map((agent, index) => <AgentBadge key={`${agent.name}-${index}`} agent={agent} step={step} compact={compact} showHarness={showHarness} />)}</span>;
}
