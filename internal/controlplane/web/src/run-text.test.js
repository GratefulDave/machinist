import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { parseJSON, sentences, splitJSON } from "./json-blocks.js";

const hostile = '<script>alert(1)</script> <img src=x onerror=alert(2)> [bad](javascript:alert(3)) <a href="javascript:alert(4)">x</a> ![p](https://example.com/p.png)';

test("JSON is found on its own lines and after an action, never in fences or at hostile cost", () => {
  assert.deepEqual(splitJSON('Before\n{"a": [1, "}"]}\nAfter').map(block => block.json ?? block.text.trim()), ["Before", { a: [1, "}"] }, "After"]);
  assert.deepEqual(splitJSON('▸ Call tool {"id": 1}').map(block => block.json ?? block.text), ["▸ Call tool ", { id: 1 }]);
  for (const text of ['```\n{"a":1}\n```', '[x] done', '{"a":1} and more', "{not json}", "{}", "[".repeat(100) + "]".repeat(100)]) {
    assert.equal(splitJSON(text).some(block => block.json !== undefined), false, text.slice(0, 40));
  }
  assert.equal(parseJSON("[".repeat(100000) + "]".repeat(100000)), undefined);
  const started = performance.now();
  splitJSON("{\n".repeat(50000));
  splitJSON("```".repeat(50000));
  sentences("`" + "A b. ".repeat(100000));
  assert.ok(performance.now() - started < 1000, "unclosed braces and backticks do not go quadratic");
  assert.deepEqual(sentences("Two defects remain. Use `a. B` here. Tests passed."), ["Two defects remain.", "Use `a. B` here.", "Tests passed."]);
});

test("a run's text renders as safe Markdown, folding JSON, and keeps its raw form", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { RunText, Result, LogText } = await server.ssrLoadModule("/src/run-text.jsx");
  const render = (component, props) => new JSDOM(renderToStaticMarkup(React.createElement(component, props))).window.document;
  const inert = document => {
    assert.equal(document.querySelector("script, img, iframe"), null);
    assert.equal([...document.querySelectorAll("*")].some(node => [...node.attributes].some(attribute => attribute.name.startsWith("on") || /^\s*(javascript|data):/i.test(attribute.value))), false);
  };
  const json = JSON.stringify({ note: hostile, "<img src=x onerror=alert(1)>": [hostile] });
  for (const [component, props] of [
    [RunText, { text: `# Title\n\n${hostile}\n\n${json}\n\n\`\`\`json\n${json}\n\`\`\`` }],
    [Result, { text: `Held. ${hostile} Tests passed.` }],
    [LogText, { agent: true, text: `▸ Read ${hostile}\n${hostile}\n${json}` }],
    [LogText, { text: `${hostile}\n${json}` }],
  ]) inert(render(component, props));

  const long = { findings: Array.from({ length: 30 }, (_, index) => ({ index, ok: true, note: null })) };
  const document = render(RunText, { text: JSON.stringify(long) });
  const root = document.querySelector("details.json-node");
  assert.equal(root.open, false, "a long one starts closed");
  assert.match(root.querySelector("summary").textContent, /1 key: findings/);
  assert.equal(document.querySelectorAll("details.json-node").length, 1, "a closed one draws nothing inside");
  assert.equal(render(RunText, { text: '{"a":{"b":1}}' }).querySelector("details.json-node details.json-node").open, true, "a short one starts open");
  assert.deepEqual([...document.querySelectorAll(".run-tools button")].map(button => button.textContent), ["Open all", "Close all", "Raw"]);

  const result = render(Result, { text: "Three defects remain. Billing tests passed. Lint did not finish." });
  assert.equal(result.querySelector(".run-verdict").textContent, "Three defects remain.");
  assert.equal(result.querySelectorAll(".run-findings li").length, 2);
  assert.ok(render(LogText, { text: "ok   package\nFAIL other" }).querySelector("pre.run-plain"), "a command's output keeps its columns");
  assert.equal(render(LogText, { text: "▸ Run tests\n**Done**" }).querySelector("strong").textContent, "Done");
});

test("Open all and Close all reach nodes a closed one had not drawn", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const { RunText } = await server.ssrLoadModule("/src/run-text.jsx");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await React.act(async () => root.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  const long = { findings: Array.from({ length: 30 }, (_, index) => ({ index })) };
  const show = () => React.act(async () => root.render(React.createElement(RunText, { text: JSON.stringify(long) })));
  const click = label => React.act(async () => [...document.querySelectorAll("button")].find(button => button.textContent === label).click());
  const count = () => document.querySelectorAll("details.json-node").length;
  await show();
  await click("Open all");
  assert.equal(count(), 32);
  await show();
  assert.equal(count(), 32, "a poll keeps what was opened");
  await click("Close all");
  assert.equal(count(), 1);
});

test("LogText renders Eastern timestamps, +delta gaps, and keeps Raw view and security intact", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { LogText, RunFrame } = await server.ssrLoadModule("/src/run-text.jsx");
  const css = await readFile(new URL("./run-text.css", import.meta.url), "utf8");
  assert.match(css, /\.run-log-gutter\s*\{[^}]*user-select:\s*none;/);

  const t0 = "2027-01-02T10:10:00Z";
  const t1 = "2027-01-02T10:10:12Z";
  const t2 = "2027-01-02T10:10:47Z";
  const t3 = "2027-01-02T10:12:52Z";
  const agentText = [
    `▸ Read ${hostile}`,
    "Thinking over changes",
    '{"ok":true}',
    "▸ Run tests",
  ].join("\n");
  const agentDoc = new JSDOM(renderToStaticMarkup(React.createElement(LogText, {
    agent: true,
    text: agentText,
    lineTimes: [t0, t1, t2, t3],
  }))).window.document;

  assert.equal(agentDoc.querySelector("script, img, iframe"), null);
  assert.equal([...agentDoc.querySelectorAll("*")].some(node => [...node.attributes].some(attr => attr.name.startsWith("on") || /^\s*(javascript|data):/i.test(attr.value))), false);

  const entries = [...agentDoc.querySelectorAll(".run-log-entry")];
  assert.equal(entries.length, 4);
  assert.equal(entries[0].querySelector(".run-log-time").textContent, "01/02 05:10:00");
  assert.equal(entries[0].querySelector(".run-log-time").getAttribute("title"), "01/02 05:10:00 EST");
  assert.equal(entries[0].querySelector(".run-log-delta"), null);
  assert.equal(entries[1].querySelector(".run-log-time").textContent, "01/02 05:10:12");
  assert.equal(entries[1].querySelector(".run-log-delta").textContent, "+12s");
  assert.equal(entries[1].getAttribute("data-gap"), null);
  assert.equal(entries[2].querySelector(".run-log-time").textContent, "01/02 05:10:47");
  assert.equal(entries[2].querySelector(".run-log-delta").textContent, "+35s");
  assert.equal(entries[2].getAttribute("data-gap"), "slow");
  assert.ok(entries[2].querySelector("details.json-node"), "JSON tree preserved inside timestamped entry");
  assert.equal(entries[3].querySelector(".run-log-time").textContent, "01/02 05:12:52");
  assert.equal(entries[3].querySelector(".run-log-delta").textContent, "+2m 5s");
  assert.equal(entries[3].getAttribute("data-gap"), "stall");

  const plainDoc = new JSDOM(renderToStaticMarkup(React.createElement(LogText, {
    text: "line a\nline b\nline c",
    lineTimes: [t0, t0, t2],
  }))).window.document;
  const plainEntries = [...plainDoc.querySelectorAll(".run-log-entry")];
  assert.equal(plainEntries.length, 2, "plain lines sharing a timestamp group together");
  assert.equal(plainEntries[0].querySelector(".run-plain").textContent, "line a\nline b");
  assert.equal(plainEntries[1].querySelector(".run-log-delta").textContent, "+47s");

  const subSecondDoc = new JSDOM(renderToStaticMarkup(React.createElement(LogText, {
    text: "line 1\nline 2",
    lineTimes: ["2027-01-02T10:10:00.900Z", "2027-01-02T10:10:01.100Z"],
  }))).window.document;
  assert.equal(subSecondDoc.querySelectorAll(".run-log-entry").length, 1, "plain lines <1s apart stay grouped across second boundary");

  const legacyDoc = new JSDOM(renderToStaticMarkup(React.createElement(LogText, {
    agent: true,
    text: "▸ Read README.md\nDone",
    lineTimes: ["", ""],
  }))).window.document;
  assert.equal(legacyDoc.querySelector(".run-log-gutter"), null, "legacy logs without timestamps render no gutter");

  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await React.act(async () => root.unmount());
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  await React.act(async () => root.render(React.createElement(
    RunFrame,
    { text: "▸ Read a\nb" },
    React.createElement(LogText, { agent: true, text: "▸ Read a\nb", lineTimes: [t0, t1] }),
  )));
  assert.equal(document.querySelectorAll(".run-log-gutter").length, 2);
  await React.act(async () => [...document.querySelectorAll("button")].find(btn => btn.textContent === "Raw").click());
  assert.equal(document.querySelector("pre.run-raw").textContent, "▸ Read a\nb");
  assert.equal(document.querySelector(".run-log-gutter"), null);
});
