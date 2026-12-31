import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

const job = { id: "t_1", title: "Fix the toasts", pr_number: 7, base_branch: "release", merge_state: "ready", can_merge: true, head_sha: "abc" };

test("the Merge button says what it will do, confirms in the page and shows the server's answer", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/jobs/t_1" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const calls = [];
  let answer;
  globalThis.fetch = async (url, init = {}) => {
    calls.push({ url, method: init.method || "GET", body: init.body });
    if (!answer) throw new TypeError("Failed to fetch");
    if (init.method !== "POST") return { ok: true, status: 200, json: async () => ({ ticket: { ...job, head_sha: "def" } }) };
    return answer;
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const { MergeAction } = await server.ssrLoadModule("/src/merge-action.jsx");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  let key = 0;
  const show = (fields, canRun = true) => act(async () => root.render(React.createElement(MergeAction, { key: ++key, ticket: { ...job, ...fields }, canRun })));
  const text = () => document.body.textContent;
  const buttons = () => [...document.querySelectorAll("button")].map(button => button.textContent);
  const click = label => act(async () => [...document.querySelectorAll("button")].find(button => button.textContent === label).click());

  for (const [fields, wantButtons, wantText] of [
    [{}, ["Merge"], ""],
    [{ merge_state: "held: Security is critical" }, ["Approve and merge"], "Held: Security is critical"],
    [{ merge_state: "waiting for CI" }, ["Merge when CI passes"], ""],
    [{ merge_state: "waiting for CI", can_merge: false, approved_by: "Sam" }, [], "Approved by Sam, waiting for CI"],
    [{ merge_state: "waiting for CI", can_merge: false }, [], "Waiting for CI"],
    [{ merge_state: "merged", can_merge: false, approved_by: "Sam" }, [], "Merged"],
    [{ merge_state: "cannot merge: it conflicts with release", can_merge: false }, [], "Cannot merge: it conflicts with release"],
    [{ merge_state: "", can_merge: false }, [], ""],
  ]) {
    await show(fields);
    assert.deepEqual(buttons(), wantButtons, fields.merge_state);
    assert.equal(text(), wantText + (wantButtons[0] || ""), fields.merge_state);
  }
  // The review's summary on lexgenius-frontend #1251, as the server sends it.
  const summary = "Server-owned checkout and the four lifecycle fixes have substantial regression coverage, but three reproduced correctness defects remain blocking. Billing (118), teams (14) and affected-caller (20) tests passed; authorization ran 572 tests with four assertion failures and one error, all reproduced on `launch/checkout`; CI-scoped Ruff, generated-client typechecking, billing OpenAPI comparison and migration checks passed, while full frontend lint did not complete.";
  const marker = " [Held by Merge Confidence: critical risk axis detected.]";
  const review = `held: the review needs a person's decision: ${summary}${marker}`;
  const showHeld = (state, more = {}) => act(async () => root.render(React.createElement(MergeAction, { key: ++key, canRun: true, holdShown: true, ticket: { ...job, merge_state: state }, ...more })));
  const block = () => document.querySelector(".merge-problems")?.textContent;

  await showHeld(review);
  assert.equal(block(), `The review found open problems:${summary}`, "the whole summary, without the marker");
  assert.equal(document.querySelector(".merge-note"), null);
  assert.ok(document.querySelector(".merge-problems + .merge-buttons > button"), "directly above the button");
  calls.length = 0;
  await click("Approve and merge");
  assert.match(document.querySelector(".merge-confirm").textContent, /The review found open problems\. Merge anyway\?/);
  answer = { ok: true, status: 200, json: async () => ({ ...job, merge_state: "merged", can_merge: false }) };
  await click("Confirm: approve and merge");
  assert.equal(JSON.parse(calls[0].body).merge_state, review, "the state is sent as the server wrote it");

  await showHeld(`${review}; it has the hold label`);
  assert.equal(document.querySelector(".merge-note").textContent, "Held: it has the hold label");
  assert.equal(block(), `The review found open problems:${summary}`);

  await showHeld(review, { compact: true });
  assert.deepEqual(buttons(), [], "a card that does not know the assessment offers no Merge");
  assert.equal(document.querySelector(".merge-action a:not(.merge-problems-line)").getAttribute("href"), "#/jobs/t_1");
  assert.equal(document.querySelector(".merge-action a:not(.merge-problems-line)").textContent, "Review");
  await showHeld(review, { compact: true, ticket: { ...job, merge_state: review, assessed: true } });
  const line = document.querySelector("a.merge-problems-line");
  assert.equal(line.textContent, `The review found open problems: ${summary}`);
  assert.equal(line.getAttribute("href"), "#/jobs/t_1", "the line opens the job, which shows it all");
  await click("Approve and merge");
  assert.match(text(), /The review found open problems\. Merge anyway\?/);
  assert.equal(document.querySelector(".merge-confirm .merge-problems").textContent, summary, "the card's question has the whole text");

  await showHeld(`held: the review needs a person's decision: ${summary} [Held by Merge Confidence: something else]`);
  assert.match(block(), /\[Held by Merge Confidence: something else\]$/, "other text shows as is");

  for (const state of ["held: Merge Confidence is 62%", `held: the review needs a person's decision: ${marker}`]) {
    await showHeld(state);
    assert.equal(text(), "Approve and merge", "the headline already says this hold");
    await showHeld(state, { holdShown: false });
    assert.match(text(), state.includes("62%") ? /Held: Merge Confidence is 62%/ : /Held: Merge Confidence found a critical risk/, "nothing else on the page says it");
  }
  await showHeld("held: it has the hold label");
  assert.match(text(), /Held: it has the hold label/);
  await click("Approve and merge");
  assert.doesNotMatch(text(), /open problems/);
  calls.length = 0;

  await show({}, false);
  assert.deepEqual(buttons(), [], "a viewer gets no button");

  const rerender = fields => act(async () => root.render(React.createElement(MergeAction, { key, ticket: { ...job, ...fields }, canRun: true })));
  await show({});
  await click("Merge");
  await rerender({ merge_state: "held: Security is critical" });
  assert.deepEqual(buttons(), ["Approve and merge"], "a hold that arrives withdraws the confirmation");

  answer = { ok: true, status: 200, json: async () => ({ ...job, merge_state: "waiting for CI", can_merge: false, approved_by: "Sam" }) };
  await show({});
  await click("Merge");
  assert.match(text(), /Merge pull request #7 Fix the toasts into release\?/);
  assert.equal(calls.length, 0, "nothing is sent before confirming");
  assert.equal(document.activeElement, document.querySelector(".merge-confirm"), "focus moves into the confirmation");
  await click("Cancel");
  assert.deepEqual(buttons(), ["Merge"]);
  assert.equal(document.activeElement.textContent, "Merge", "focus returns to the button");
  await click("Merge");
  await click("Confirm: merge");
  assert.deepEqual(calls[0], { url: "/machinist/jobs/t_1/merge", method: "POST", body: JSON.stringify({ head_sha: "abc", merge_state: "ready" }) });
  assert.equal(text(), "Approved by Sam, waiting for CI");

  answer = { ok: false, status: 409, json: async () => ({ error: "The pull request has new commits. Look again." }) };
  calls.length = 0;
  await show({ base_branch: "" });
  await click("Merge");
  assert.match(text(), /into the default branch\?/);
  await click("Confirm: merge");
  assert.equal(document.querySelector('[role="alert"]').textContent, "The pull request has new commits. Look again.");
  calls.length = 0;
  await click("Merge");
  await click("Confirm: merge");
  assert.equal(calls[0].body, JSON.stringify({ head_sha: "def", merge_state: "ready" }), "a refusal reads the job again");

  calls.length = 0;
  await show({ merge_state: "held: Security is critical" });
  await click("Approve and merge");
  await click("Confirm: approve and merge");
  assert.equal(calls[0].body, JSON.stringify({ head_sha: "abc", merge_state: "held: Security is critical" }), "the hold the person was shown is sent");

  const unanswered = "The connection was lost, so the merge may already have been accepted.";
  const alert = () => document.querySelector('[role="alert"]').textContent;
  answer = { ok: true, status: 200, json: async () => { throw new SyntaxError("Unexpected end of JSON input"); } };
  calls.length = 0;
  await show({});
  await click("Merge");
  await click("Confirm: merge");
  assert.equal(alert(), unanswered);
  assert.deepEqual(calls.map(call => call.method), ["POST", "GET"], "the job is read again");

  answer = null;
  await show({});
  await click("Merge");
  await click("Confirm: merge");
  assert.equal(alert(), `${unanswered} Reload the page to see where it stands.`);
});
