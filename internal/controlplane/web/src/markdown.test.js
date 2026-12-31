import assert from "node:assert/strict";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

const samples = [
  "[error]: refused\n[warn]: retrying in 5s\n[^1]: a footnote nobody cites",
  "Edited __init__.py and _private_name, then ran __main__ with a_b_c.",
  "2. second step\n5. fifth step\n9. ninth step",
  "Took ~5 minutes and ~6 MB.",
  "a && b written as &amp;&amp; in HTML",
  "<error>boom</error>\n\n<!-- note -->",
  '{\n  "name": "cut",\n  "items": [\n    1,\n',
  "> ".repeat(4000) + "deep quote",
  "- ".repeat(2000) + "deep list",
];
const words = text => text.match(/[\p{L}\p{N}_]+/gu) || [];

test("what an agent wrote is all on the page", { timeout: 30000 }, async context => {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  context.after(() => server.close());
  const { Blocks } = await server.ssrLoadModule("/src/run-text.jsx");
  const html = text => renderToStaticMarkup(React.createElement(Blocks, { text }));
  for (const sample of samples) {
    const shown = html(sample).replace(/<li value="(\d+)"/g, " $1 <li").replace(/<[^>]*>/g, " ");
    for (const word of words(sample)) assert.ok(shown.includes(word), `${word} is missing from ${sample.slice(0, 40)}`);
  }
  assert.match(html(samples[1]), /__init__\.py and _private_name/);
  assert.match(html(samples[2]), /value="5"[\s\S]*value="9"/);
  assert.match(html("&amp;"), /&amp;amp;/);
  assert.match(html(samples[6]), /<pre class="run-plain">\{\n  &quot;name&quot;/);
  assert.match(html("**bold** and *it*"), /<strong>bold<\/strong> and <em>it<\/em>/);
});
