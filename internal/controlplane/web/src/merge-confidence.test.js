import assert from "node:assert/strict";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const axis = (status, reason = "Fine.") => ({ score: 3, status, reason });
const confidence = { confidence_pct: 92, band: "high", hold: false, axes: {
  blast_radius: axis("ok"), performance: axis("ok"), security: axis("ok"), drift: axis("ok"), reversibility: axis("ok"),
} };
const report = "## Merge confidence\n\n| Check | Status | Summary |\n| --- | :---: | --- |\n| Security | ❌ | Copied. |\n\nReviewed commit: abc123";

test("missing or malformed Merge Confidence says so and never looks approved", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { MergePanel, withoutConfidenceReport } = await server.ssrLoadModule("/src/merge-confidence.jsx");
  const panel = props => new JSDOM(renderToStaticMarkup(React.createElement(MergePanel, props))).window.document.querySelector(".merge-panel");

  assert.equal(panel({}), null);
  for (const [props, text] of [
    [{ expected: true }, /Merge Confidence is missing/],
    [{ confidence: { confidence_pct: 92, band: "high", hold: false } }, /could not be read/],
    [{ confidence: { ...confidence, hold: undefined } }, /could not be read/],
    [{ confidence: { ...confidence, band: "great" } }, /could not be read/],
    [{ confidence: { ...confidence, axes: { ...confidence.axes, security: axis("passed") } } }, /could not be read/],
    [{ earlier: { hold: true } }, /could not be read/],
  ]) {
    const shown = panel(props);
    assert.match(shown.textContent, text);
    assert.notEqual(shown.dataset.tone, "clear");
    assert.doesNotMatch(shown.textContent, /92%|Not held|All checks passed/);
    assert.equal(shown.querySelector(".merge-confidence, .merge-squares"), null);
  }

  const eligible = panel({ confidence, mergeState: "ready" });
  assert.equal(eligible.dataset.tone, "clear");
  assert.equal(eligible.querySelectorAll(".merge-squares span").length, 5);
  assert.match(eligible.textContent, /92% · Not held for human review\..*All checks passed/);
  for (const [mergeState, word] of [["held: the review needs a person's decision", /^Held/], ["cannot merge: it conflicts", /^Cannot merge/], ["waiting for CI", /^Waiting for CI/], ["merged", /^Merged/]]) {
    assert.match(panel({ confidence, mergeState }).querySelector("h2").textContent, word, mergeState);
  }
  assert.equal(panel({ confidence, ci: React.createElement("p", { id: "ci" }, "CI passed") }).querySelector(".merge-card > h2 + *").id, "ci", "the CI line stands right under the header");

  assert.equal(withoutConfidenceReport(`Done.\n\n${report}\n\n## Tests\n\nAll pass.`), "Done.\n\nReviewed commit: abc123\n\n## Tests\n\nAll pass.");
  assert.equal(withoutConfidenceReport(`Done.\n<!-- superplane:merge-confidence:start -->\n${report}\n<!-- superplane:merge-confidence:end -->`), "Done.\nReviewed commit: abc123");
  assert.equal(withoutConfidenceReport("| Check | Status | Summary |"), "| Check | Status | Summary |");
  const blank = `## Merge confidence\n${"\n".repeat(5000)}no table`;
  const started = performance.now();
  assert.equal(withoutConfidenceReport(blank), blank);
  assert.ok(performance.now() - started < 1000, "many blank lines do not backtrack");
});

test("the job page shows Merge Confidence once, and keeps the text when it has no card", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { JobView } = await server.ssrLoadModule("/src/job-page.jsx");
  const page = extra => renderToStaticMarkup(React.createElement(JobView, { detail: {
    ticket: { id: "t_1", state: "done", pr_number: 7, pr_url: "https://github.com/o/r/pull/7", created_at: "2026-01-01T00:00:00Z" },
    entries: [], steps: [{ name: "confidence" }],
    runs: [{ id: "run_1", kind: "agent", status: "succeeded", stages: [], report: { summary: `Fixed it.\n\n${report}` }, ...extra }],
  } }));
  assert.doesNotMatch(page({ confidence }), /Copied\./);
  assert.match(page({ confidence }), /Fixed it\./);
  assert.match(page({}), /Copied\./);
  assert.match(page({}), /Merge Confidence is missing/);
});

test("an unassessed change is never offered as an ordinary merge, and the pull request can be read first", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { JobView } = await server.ssrLoadModule("/src/job-page.jsx");
  const controls = (extra, ticket) => [...new JSDOM(renderToStaticMarkup(React.createElement(JobView, { role: "admin", detail: {
    ticket: { id: "t_1", state: "done", pr_number: 7, pr_url: "https://github.com/o/r/pull/7", created_at: "2026-01-01T00:00:00Z", merge_state: "ready", can_merge: true, head_sha: "abc", ...ticket },
    entries: [], steps: [{ name: "confidence" }],
    runs: [{ id: "run_1", kind: "agent", status: "succeeded", stages: [], ...extra }],
  } }))).window.document.querySelectorAll(".merge-buttons > *")].map(node => node.textContent);

  assert.deepEqual(controls({ confidence }), ["Merge", "Review PR #7"]);
  assert.deepEqual(controls({ confidence: { ...confidence, hold: true } }, { merge_state: "held: Security is critical" }), ["Review PR #7", "Approve and merge"]);
  assert.deepEqual(controls({}), ["Review PR #7", "Merge without assessment"]);
  assert.deepEqual(controls({ confidence: { confidence_pct: 92 } }), ["Review PR #7", "Merge without assessment"]);
  assert.deepEqual(controls({}, { state: "running", merge_state: "waiting for CI" }), ["Review PR #7", "Merge without assessment when CI passes"]);
  assert.deepEqual(controls({ confidence }, { merge_state: "", can_merge: false }), ["Review PR #7"]);
  assert.match(renderToStaticMarkup(React.createElement(JobView, { detail: {
    ticket: { id: "t_1", state: "done", pr_number: 7, merge_state: "held: Merge Confidence is 62%", created_at: "2026-01-01T00:00:00Z" },
    entries: [], steps: [{ name: "confidence" }], runs: [{ id: "run_1", kind: "agent", status: "succeeded", stages: [], confidence: { hold: true } }],
  } })), /Held: Merge Confidence is 62%/, "an unreadable assessment does not stand in for the hold");
});
