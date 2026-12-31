import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";
import { asksOwner, cardQuestion, holdSentences, ownerQuestion, screenshots } from "./decision.js";
import { boardOf } from "./jobs.js";

const now = new Date().toISOString();
const ticket = { id: "t_1", title: "Add campaign reviews", repo: "owner/repo", state: "pr_ready", pr_state: "open", pr_number: 7, base_branch: "launch/dashboard", can_merge: true, head_sha: "abc", merge_state: "ready", created_at: now, updated_at: now };
const labelled = { ...ticket, merge_state: 'held: the pull request has the label "hold"' };
const confidence = { ...ticket, merge_state: "held: Merge Confidence is 64%" };
const waiting = { ...ticket, can_merge: false, merge_state: "waiting for CI", shipping: '{"hold":""}' };
const closed = { ...ticket, pr_state: "closed", can_merge: false, merge_state: "cannot merge: the pull request was closed" };
// The layout of a pull request text that publish.md writes.
const body = `## Summary

Adds reviews for matched campaigns.

**Product decision needed (Problem 3 not fixed):** see Assumptions.

![after](https://github.com/user-attachments/assets/1) ![elsewhere](https://example.com/x.png)

## Not checked
- Cloud CI does not run these tests.

## Assumptions
- DECISION NEEDED, problem 3 is NOT fixed: nothing records the end. Question for the owner: who or what marks the end? (a) staff in admin (recommended), (b) the law firm, or (c) an end date from the agreement. Once chosen, it needs one new field.`;

test("a held pull request says who holds it and why", () => {
  assert.deepEqual(holdSentences(labelled.merge_state), ['The "hold" label on the pull request holds it. Machinist does not know who added the label.']);
  assert.deepEqual(holdSentences(confidence.merge_state), ["Merge Confidence scored it 64%, too low to merge by itself."]);
  assert.deepEqual(holdSentences("held: the review needs a person's decision: Pick an end date. [Held by Merge Confidence: critical risk axis detected.]"), ["Merge Confidence found a critical risk.", "The review asks a person to decide.", "Pick an end date."]);
});

test("an open question comes with its choices", () => {
  const asked = ownerQuestion(body);
  assert.equal(asked.question, "Who or what marks the end?");
  assert.deepEqual(asked.options.map(option => option.text), ["staff in admin (recommended)", "the law firm", "an end date from the agreement"]);
  assert.equal(ownerQuestion("## Summary\n\nNothing to ask."), null);
  assert.equal(cardQuestion(ticket, body), "Who or what marks the end? Nothing records the end.");
  assert.equal(asked.context, "nothing records the end.");
  assert.equal(cardQuestion(ticket, ""), "Merge into launch/dashboard?");
  assert.deepEqual(screenshots(body), ["https://github.com/user-attachments/assets/1"]);
});

test("only jobs that wait for the owner are in Needs you", () => {
  assert.ok(asksOwner(ticket) && asksOwner(labelled) && asksOwner(confidence) && asksOwner({ state: "waiting" }));
  assert.ok(!asksOwner(waiting) && !asksOwner(closed) && !asksOwner({ state: "working" }));
  const board = boardOf([ticket, { ...waiting, id: "w" }, { ...closed, id: "c" }]);
  assert.deepEqual(board.needs_you.map(job => job.ticket.id), ["t_1"]);
  assert.deepEqual(board.running.map(job => [job.ticket.id, job.state]), [["w", "waiting_for_ci"]]);
  assert.deepEqual(board.done.map(job => job.ticket.id), ["c"]);
});

test("the job page puts the decision first, and only when there is one", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { JobView } = await server.ssrLoadModule("/src/job-page.jsx");
  const { Decision } = await server.ssrLoadModule("/src/decision.jsx");
  const page = item => renderToStaticMarkup(React.createElement(JobView, { detail: { ticket: item } }));

  for (const item of [ticket, labelled, confidence]) {
    const html = page(item);
    assert.ok(html.indexOf("Your decision") > 0 && html.indexOf("Your decision") < html.indexOf("<h1"), html);
    assert.equal(html.split("Approve and merge into launch/dashboard").length, 2, "one merge button");
    assert.match(html, />Send back</);
  }
  for (const item of [waiting, closed]) assert.doesNotMatch(page(item), /Your decision/);

  const asked = renderToStaticMarkup(React.createElement(Decision, { ticket: labelled, text: { body }, canRun: true }));
  assert.match(asked, /<h2[^>]*>Nothing records the end\. Who or what marks the end\?</);
  assert.match(asked, /<button type="button" aria-pressed="false"><b>a<\/b>/);
  assert.match(asked, /The hold label stays\./);
  assert.match(asked, /Your answer/);
  assert.match(asked, /Merging now leaves the question open\. Approving removes the hold label\./);
  assert.match(asked, /Cloud CI does not run these tests\./);
  // A question the next run left in the text is not asked a second time.
  const said = { question: "Nothing records the end. Who or what marks the end? (a) staff in admin (recommended) (b) the law firm (c) an end date from the agreement", answer: "(b) the law firm" };
  const again = renderToStaticMarkup(React.createElement(Decision, { ticket: labelled, text: { body, answers: [said] }, canRun: true }));
  assert.match(again, /You answered:<\/strong> \(b\) the law firm/);
  assert.match(again, /<h2[^>]*>Merge into launch\/dashboard\?</);
  assert.doesNotMatch(again, /Send answer|aria-pressed|leaves the question open/);
  assert.match(again, /still asks this\. Check that your answer was carried out\./);
  assert.equal(cardQuestion(ticket, body, [said]), "Merge into launch/dashboard?");
  const offered = renderToStaticMarkup(React.createElement(Decision, { ticket: labelled, text: { body: body.replace("the law firm", "the agency"), answers: [said] }, canRun: true }));
  assert.match(offered, /Send answer/, "other choices are another question");
  const changed = renderToStaticMarkup(React.createElement(Decision, { ticket: labelled, text: { body, answers: [{ ...said, question: "Another question?" }] }, canRun: true }));
  assert.match(changed, /Send answer/);
  // The page may not load images from GitHub, so a screenshot is a link.
  assert.doesNotMatch(asked, /<img/);
  assert.match(asked, /user-attachments\/assets\/1"[^>]*>Screenshot 1, opens on GitHub</);
});

test("on a phone the two actions stack", () => {
  const css = readFileSync(new URL("./decision.css", import.meta.url), "utf8");
  assert.match(css, /@media \(max-width: 640px\)[\s\S]*\.decision-actions \{ grid-template-columns: minmax\(0, 1fr\); \}/);
});
