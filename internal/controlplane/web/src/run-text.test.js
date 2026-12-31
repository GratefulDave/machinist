import assert from "node:assert/strict";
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
