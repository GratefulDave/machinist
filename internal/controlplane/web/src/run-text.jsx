import React, { useMemo, useState } from "react";
import { Button } from "@/components/ui/button";
import { actionPrefix, formatDelta, formatLogTimestamp, formatLogTimestampFull, gapTone } from "./step-log.js";
import { MarkdownText } from "./markdown.jsx";
import { JsonAll, JsonTree } from "./json-tree.jsx";
import { sentences, splitJSON } from "./json-blocks.js";
import "./run-text.css";

// Frame gives a run's text its controls: the text as written, and opening or
// closing all its JSON. The controls sit outside the text itself.
function Frame({ text, className = "", footer = null, children }) {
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
    {footer}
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

function buildLineStarts(text) {
  const starts = [0];
  for (let i = 0; i < text.length; i += 1) {
    if (text.charCodeAt(i) === 10) starts.push(i + 1);
  }
  return starts;
}

function lineIndexAt(lineStarts, offset) {
  let lo = 0;
  let hi = lineStarts.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (lineStarts[mid] <= offset) lo = mid;
    else hi = mid - 1;
  }
  return lo;
}

function firstContentOffset(source, start, end) {
  let idx = start;
  while (idx < end && /\s/.test(source[idx])) idx += 1;
  return idx < end ? idx : start;
}

function pushPlainParts(target, text, startOffset, endOffset, lineStarts, lineTimes) {
  let trimStart = startOffset;
  let trimEnd = endOffset;
  while (trimStart < trimEnd && text[trimStart] === "\n") trimStart += 1;
  while (trimEnd > trimStart && text[trimEnd - 1] === "\n") trimEnd -= 1;
  if (trimStart >= trimEnd) return;
  let pos = trimStart;
  let groupStart = trimStart;
  let groupTime = "";
  let groupMs = NaN;
  while (pos < trimEnd) {
    const nl = text.indexOf("\n", pos);
    const lineEnd = nl === -1 || nl >= trimEnd ? trimEnd : nl;
    const rawTime = lineTimes[lineIndexAt(lineStarts, pos)] || "";
    const ms = rawTime ? Date.parse(rawTime) : NaN;
    if (groupStart === pos) {
      groupTime = rawTime;
      groupMs = ms;
    } else if (Number.isFinite(ms)) {
      if (!Number.isFinite(groupMs)) {
        groupTime = rawTime;
        groupMs = ms;
      } else if (ms - groupMs >= 1000) {
        const slice = text.slice(groupStart, pos).replace(/\n$/, "");
        target.push({ plain: slice, time: groupTime });
        groupStart = pos;
        groupTime = rawTime;
        groupMs = ms;
      }
    }
    pos = lineEnd + 1;
  }
  const rest = text.slice(groupStart, trimEnd);
  if (rest) target.push({ plain: rest, time: groupTime });
}

function pushMarkdownParts(target, text, startOffset, endOffset, lineStarts, lineTimes) {
  let pos = startOffset;
  let groupStart = -1;
  let groupTime = "";
  let groupMs = NaN;
  let inFence = false;
  let fenceMark = "";
  let prevNonEmptyTable = false;

  const flush = upTo => {
    if (groupStart < 0) return;
    const slice = text.slice(groupStart, upTo);
    if (slice.trim()) target.push({ text: slice, time: groupTime });
    groupStart = -1;
    groupTime = "";
    groupMs = NaN;
  };

  while (pos < endOffset) {
    const nl = text.indexOf("\n", pos);
    const lineEnd = nl === -1 || nl >= endOffset ? endOffset : nl;
    const line = text.slice(pos, lineEnd);
    const nextPos = nl === -1 || nl >= endOffset ? endOffset : nl + 1;
    const fenceMatch = /^ {0,3}(```|~~~)/.exec(line);
    const isTableRow = !inFence && /^\s*\|/.test(line);
    const nonEmpty = line.trim().length > 0;
    const rawTime = lineTimes[lineIndexAt(lineStarts, pos)] || "";
    const ms = rawTime ? Date.parse(rawTime) : NaN;

    if (groupStart < 0) {
      if (nonEmpty) {
        groupStart = pos;
        groupTime = rawTime;
        groupMs = ms;
      }
    } else if (!inFence && !isTableRow && !prevNonEmptyTable && nonEmpty && Number.isFinite(ms)) {
      if (!Number.isFinite(groupMs)) {
        groupTime = rawTime;
        groupMs = ms;
      } else if (ms - groupMs >= 1000) {
        flush(pos);
        groupStart = pos;
        groupTime = rawTime;
        groupMs = ms;
      }
    }

    if (fenceMatch) {
      const mark = fenceMatch[1];
      if (!inFence) {
        inFence = true;
        fenceMark = mark;
      } else if (mark === fenceMark) {
        inFence = false;
        fenceMark = "";
      }
    }
    if (nonEmpty) prevNonEmptyTable = isTableRow;
    else prevNonEmptyTable = false;
    pos = nextPos;
  }
  flush(endOffset);
}

// LogText is a step's output. An agent writes Markdown between its actions;
// a command's output keeps its columns.
export function LogText({ text, agent, lineTimes }) {
  const markdown = agent || text.startsWith(actionPrefix) || text.includes(`\n${actionPrefix}`);
  const hasTimes = Array.isArray(lineTimes) && lineTimes.some(Boolean);
  const blocks = useMemo(() => {
    const rawBlocks = splitJSON(text);
    if (!hasTimes) {
      return rawBlocks.flatMap(block => {
        if (block.text === undefined) return [block];
        if (!markdown) return [{ plain: block.text.replace(/^\n+|\n+$/g, "") }];
        // Action lines are their own rows; the message between them is one block.
        return block.text.split(/^(▸ .*)$/m).filter(part => part.trim())
          .map(part => part.startsWith(actionPrefix) ? { action: part.slice(actionPrefix.length) } : { text: part });
      });
    }
    const lineStarts = buildLineStarts(text);
    const items = [];
    for (const block of rawBlocks) {
      const base = block.offset ?? 0;
      if (block.json !== undefined) {
        items.push({ json: block.json, time: lineTimes[lineIndexAt(lineStarts, base)] || "" });
        continue;
      }
      if (block.plain !== undefined) {
        const contentOff = firstContentOffset(text, base, base + block.plain.length);
        items.push({ plain: block.plain, time: lineTimes[lineIndexAt(lineStarts, contentOff)] || "" });
        continue;
      }
      const segment = block.text;
      if (!markdown) {
        pushPlainParts(items, text, base, base + segment.length, lineStarts, lineTimes);
        continue;
      }
      const actionRe = /^(▸ .*)$/gm;
      let pos = 0;
      for (let match = actionRe.exec(segment); match; match = actionRe.exec(segment)) {
        if (match.index > pos) {
          pushMarkdownParts(items, text, base + pos, base + match.index, lineStarts, lineTimes);
        }
        items.push({
          action: match[1].slice(actionPrefix.length),
          time: lineTimes[lineIndexAt(lineStarts, base + match.index)] || "",
        });
        pos = match.index + match[1].length;
      }
      if (pos < segment.length) {
        pushMarkdownParts(items, text, base + pos, base + segment.length, lineStarts, lineTimes);
      }
    }
    let prevMs = NaN;
    return items.map(item => {
      const ms = item.time ? Date.parse(item.time) : NaN;
      const valid = Number.isFinite(ms);
      const timeLabel = valid ? formatLogTimestamp(ms) : "";
      const timeFull = valid ? formatLogTimestampFull(ms) : "";
      const isoTime = valid ? new Date(ms).toISOString() : "";
      let deltaLabel = "";
      let gap = "";
      if (valid) {
        if (Number.isFinite(prevMs) && ms >= prevMs) {
          const deltaMs = ms - prevMs;
          if (deltaMs >= 1000) {
            deltaLabel = formatDelta(deltaMs);
            gap = gapTone(deltaMs);
          }
        }
        if (!Number.isFinite(prevMs) || ms >= prevMs) prevMs = ms;
      }
      return { ...item, timeLabel, timeFull, isoTime, deltaLabel, gap };
    });
  }, [text, markdown, hasTimes, lineTimes]);

  if (!hasTimes) {
    return blocks.map((block, index) => block.json !== undefined ? <JsonTree key={index} value={block.json} />
      : block.plain !== undefined ? <pre key={index} className="run-plain">{block.plain}</pre>
        : block.action !== undefined ? <div key={index} className="run-action"><span aria-hidden="true">▸</span> {block.action}</div>
          : <MarkdownText key={index} text={block.text} />);
  }

  return <div className="run-log-entries">
    {blocks.map((entry, index) => (
      <div key={index} className="run-log-entry" data-gap={entry.gap || undefined}>
        <span className="run-log-gutter" aria-hidden={entry.timeLabel ? undefined : "true"}>
          {entry.timeLabel && <time className="run-log-time" dateTime={entry.isoTime} title={entry.timeFull}>{entry.timeLabel}</time>}
          {entry.deltaLabel && <span className="run-log-delta" data-gap={entry.gap || undefined}>{entry.deltaLabel}</span>}
        </span>
        <div className="run-log-content">
          {entry.json !== undefined ? <JsonTree value={entry.json} />
            : entry.plain !== undefined ? <pre className="run-plain">{entry.plain}</pre>
              : entry.action !== undefined ? <div className="run-action"><span aria-hidden="true">▸</span> {entry.action}</div>
                : <MarkdownText text={entry.text} />}
        </div>
      </div>
    ))}
  </div>;
}

export { Frame as RunFrame };
