import assert from "node:assert/strict";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";
import { textConfidence } from "./pr-confidence.js";

const now = new Date().toISOString();
const body = `## Merge Confidence

**Overall: 65% (Low)** — Held for human review

| Axis | Score | Status | Assessment |
| --- | --- | --- | --- |
| Blast radius | 2/5 (lower better) | OK | Frontend only. |
| Drift from Spec | 4/5 (lower better) | Critical | Rows stay unclickable. |
| Reversibility | 5/5 (higher better) | OK | A revert is trivial. |
| Security | 5/5 (higher better) | CAUTION | Allowlists hold \\| pipes. |
| Performance | 5/5 (higher better) | OK | Less work per row. |

## Review

- **Verdict:** human_decision_needed
`;

test("the five checks are read from a pull request's text", () => {
  const read = textConfidence(body);
  assert.deepEqual([read.percent, read.band, read.hold], [65, "low", true]);
  assert.equal(read.axes.drift.status, "critical");
  assert.equal(read.axes.security.status, "caution");
  assert.equal(read.axes.security.reason, "Allowlists hold | pipes.");
  assert.match(read.review, /human_decision_needed/);
  const bare = textConfidence(body.replace(/^\*\*Overall.*$/m, "**Overall:** Held for human review. the review needs a decision"));
  assert.deepEqual([bare.percent, bare.hold], [null, true]);
  assert.equal(textConfidence("## Summary\n\nNo table."), null);
  assert.equal(textConfidence(body.replace(/^\| Security.*$/m, "")), null, "four checks are not an assessment");
});

test("a job with nothing stored shows the text's table and never says it is missing", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { JobView } = await server.ssrLoadModule("/src/job-page.jsx");
  const ticket = { id: "t_1", title: "Order rows", repo: "owner/repo", state: "pr_ready", pr_state: "open", pr_number: 7, can_merge: true, head_sha: "abc", merge_state: "held: 65% (Low)", created_at: now, updated_at: now };
  const page = prText => renderToStaticMarkup(React.createElement(JobView, { detail: { ticket, steps: [{ name: "confidence" }] }, prText }));
  const shown = page({ body, updated_at: now });
  assert.match(shown, /merge-confidence-overall">Merge Confidence 65%</);
  assert.ok(shown.indexOf("Drift from") < shown.indexOf("Blast radius"), "the failed check comes first");
  assert.match(shown, /From the pull request text, last changed <time/);
  assert.match(shown, /Rows stay unclickable\./);
  assert.match(shown, /Review findings/);
  assert.match(page({ body: body.replace("Frontend only.", "Only `__init__.py` changes."), updated_at: now }), /Only <code>__init__\.py<\/code> changes\./);
  assert.doesNotMatch(shown, /missing|not been assessed|without assessment/);
  // A job that waits for its owner shows the score, not a verdict that could
  // contradict the decision, and no code words.
  assert.doesNotMatch(shown, /human_decision_needed/);
  assert.match(shown, /Needs your decision/);
  assert.match(page({ failed: true }), /Merge Confidence is missing/);
  // A hold Machinist keeps is never contradicted by text that says it is clear.
  ticket.merge_state = "held: 78% (Medium)";
  const clear = page({ body: body.replace("65%", "78%").replace(/held for human review/i, "not held for human review"), updated_at: now });
  assert.doesNotMatch(clear, /overall">[^<]*Not held/);
  assert.doesNotMatch(clear, /Held: 78%/);
});
