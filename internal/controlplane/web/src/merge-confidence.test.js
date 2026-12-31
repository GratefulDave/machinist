import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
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

function splitSelectors(prelude) {
  const selectors = [];
  let depth = 0;
  let start = 0;
  for (let index = 0; index < prelude.length; index += 1) {
    if (prelude[index] === "(") depth += 1;
    else if (prelude[index] === ")") depth -= 1;
    else if (prelude[index] === "," && depth === 0) {
      const part = prelude.slice(start, index).trim();
      if (part) selectors.push(part);
      start = index + 1;
    }
  }
  const tail = prelude.slice(start).trim();
  if (tail) selectors.push(tail);
  return selectors;
}

function cssRules(css) {
  const rules = [];
  const source = css.replace(/\/\*[\s\S]*?\*\//g, "");
  let index = 0;
  while (index < source.length) {
    const open = source.indexOf("{", index);
    if (open < 0) break;
    const prelude = source.slice(index, open).trim();
    let depth = 1;
    let close = open + 1;
    while (close < source.length && depth > 0) {
      if (source[close] === "{") depth += 1;
      else if (source[close] === "}") depth -= 1;
      close += 1;
    }
    const body = source.slice(open + 1, close - 1).trim();
    if (prelude.startsWith("@media")) rules.push(...cssRules(body));
    else rules.push({ selectors: splitSelectors(prelude), body });
    index = close;
  }
  return rules;
}

test("merge-confidence CSS does not leak check-grid or reset rules into expanded review Markdown", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { MergePanel } = await server.ssrLoadModule("/src/merge-confidence.jsx");
  const review = [
    "- **Verdict:** `accepted`",
    "- **Summary:** Wording updated cleanly with `npm run lint` and `tsc --noEmit` passing.",
    "- **First-review findings:**",
    "  1. `src/components/example/Widget.tsx:14` — Removed unused mock assertion. — **Addressed**.",
    "",
    "### Follow-up notes",
    "",
    "A separate paragraph after a nested list.",
    "",
    "#### Details",
    "",
    "Another paragraph with `inline.code()`.",
  ].join("\n");
  const document = new JSDOM(renderToStaticMarkup(React.createElement(MergePanel, { confidence, review, mergeState: "ready" }))).window.document;
  const rules = cssRules(await readFile(new URL("./merge-confidence.css", import.meta.url), "utf8"));
  const leaks = /display\s*:\s*grid|grid-template-columns|list-style\s*:\s*none|-webkit-line-clamp|(?<![-\w])border\s*:|margin\s*:\s*0\b/i;

  const checkList = document.querySelector(".merge-confidence > ul");
  const checkItem = document.querySelector(".merge-confidence > ul > li[data-level]");
  const checkReason = document.querySelector(".merge-confidence > ul > li[data-level] > p");
  const matched = (node, pattern) => rules.some(rule => pattern.test(rule.body) && rule.selectors.some(selector => {
    const base = selector.replace(/::[\w-]+/g, "");
    try { return base && node.matches(base); } catch { return false; }
  }));

  assert.ok(matched(checkList, /display\s*:\s*grid/i), "check list must stay a CSS grid");
  assert.ok(matched(checkList, /list-style\s*:\s*none/i), "check list must suppress bullets");
  assert.ok(matched(checkItem, /grid-template-columns/i), "check item must keep its 3-column layout");
  assert.ok(matched(checkReason, /-webkit-line-clamp/i), "check reason must keep its 4-line clamp");
  assert.ok(matched(checkReason, /margin\s*:\s*0\b/i), "check reason must keep margin: 0");

  const markdownNodes = [...document.querySelectorAll(".merge-findings-body .markdown :is(ul, ol, li, p, h2, h3, h4, code)")];
  assert.ok(markdownNodes.length >= 10, "expected nested review Markdown nodes");
  for (const rule of rules) {
    if (!leaks.test(rule.body)) continue;
    for (const selector of rule.selectors) {
      const base = selector.replace(/::[\w-]+/g, "");
      if (!base) continue;
      for (const node of document.querySelectorAll(base)) {
        assert.equal(markdownNodes.includes(node), false, `selector "${selector}" (${rule.body}) leaked onto <${node.tagName.toLowerCase()}> inside .merge-findings-body .markdown`);
      }
    }
  }
});
