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
  const marker = "held: the review needs a person's decision: Fine. [Held by Merge Confidence: critical risk axis detected.]";
  const showHeld = (state, holdShown) => act(async () => root.render(React.createElement(MergeAction, { key: ++key, holdShown, canRun: true, ticket: { ...job, merge_state: state } })));
  await showHeld(marker, true);
  assert.equal(text(), "Approve and merge", "the headline already says this hold");
  await showHeld(`${marker}; it has the hold label`, true);
  assert.match(text(), /it has the hold label/);
  await showHeld("held: it has the hold label", true);
  assert.match(text(), /Held: it has the hold label/);
  await showHeld(marker, false);
  assert.match(text(), /Held by Merge Confidence/, "nothing else on the page says it");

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
