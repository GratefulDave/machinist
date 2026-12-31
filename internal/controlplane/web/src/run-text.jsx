import React, { useMemo, useState } from "react";
import { Button } from "@/components/ui/button";
import { actionPrefix } from "./step-log.js";
import { MarkdownText } from "./markdown.jsx";
import { JsonAll, JsonTree } from "./json-tree.jsx";
import { sentences, splitJSON } from "./json-blocks.js";
import "./run-text.css";

// Frame gives a run's text its controls: the text as written, and opening or
// closing all its JSON. The controls sit outside the text itself.
function Frame({ text, className = "", children }) {
  const [raw, setRaw] = useState(false);
  const [all, setAll] = useState(null);
  return <div className={`run-text ${className}`.trim()}>
    <div className="run-tools">
      {!raw && <span className="run-json-all">
        <Button variant="ghost" size="sm" onClick={() => setAll({ open: true })}>Open all</Button>
        <Button variant="ghost" size="sm" onClick={() => setAll({ open: false })}>Close all</Button>
      </span>}
      <Button variant="ghost" size="sm" aria-pressed={raw} onClick={() => setRaw(value => !value)}>Raw</Button>
    </div>
    <div className="run-body">{raw ? <pre className="run-raw">{text}</pre> : <JsonAll.Provider value={all}>{children}</JsonAll.Provider>}</div>
  </div>;
}

// Blocks renders a text's Markdown and, between it, the JSON it holds.
export function Blocks({ text, className }) {
  const blocks = useMemo(() => splitJSON(text), [text]);
  return blocks.map((block, index) => block.json !== undefined
    ? <JsonTree key={index} value={block.json} />
    : block.plain !== undefined ? <pre key={index} className="run-plain">{block.plain}</pre>
    : <MarkdownText key={index} text={block.text} className={className} />);
}

// RunText is a message a run wrote.
export function RunText({ text, className }) {
  return <Frame text={text}><Blocks text={text} className={className} /></Frame>;
}

// Result is a run's summary: its verdict first, then what it found. A summary
// written as one paragraph is listed sentence by sentence.
export function Result({ text }) {
  const wall = !/\n/.test(text.trim()) && !/^\s*[[{]/.test(text);
  const [verdict, ...findings] = wall ? sentences(text.trim()) : [];
  return <Frame text={text} className="run-result">
    {findings.length > 1 ? <>
      <MarkdownText text={verdict} className="prose run-verdict" />
      <ul role="list" className="run-findings">{findings.map((finding, index) => <li key={index}><MarkdownText text={finding} className="prose" /></li>)}</ul>
    </> : <Blocks text={text} className="prose" />}
  </Frame>;
}

// LogText is a step's output. An agent writes Markdown between its actions;
// a command's output keeps its columns.
export function LogText({ text, agent }) {
  const markdown = agent || text.startsWith(actionPrefix) || text.includes(`\n${actionPrefix}`);
  const blocks = useMemo(() => splitJSON(text).flatMap(block => {
    if (block.text === undefined) return [block];
    if (!markdown) return [{ plain: block.text.replace(/^\n+|\n+$/g, "") }];
    // Action lines are their own rows; the message between them is one block.
    return block.text.split(/^(▸ .*)$/m).filter(part => part.trim())
      .map(part => part.startsWith(actionPrefix) ? { action: part.slice(actionPrefix.length) } : { text: part });
  }), [text, markdown]);
  return blocks.map((block, index) => block.json !== undefined ? <JsonTree key={index} value={block.json} />
    : block.plain !== undefined ? <pre key={index} className="run-plain">{block.plain}</pre>
      : block.action !== undefined ? <div key={index} className="run-action"><span aria-hidden="true">▸</span> {block.action}</div>
        : <MarkdownText key={index} text={block.text} />);
}

export { Frame as RunFrame };
