import React, { createContext, useContext, useEffect, useState } from "react";

const maxEntries = 300;
const shortLines = 20;

// JsonAll carries the last "Open all" or "Close all" to every node, also to
// those drawn later.
export const JsonAll = createContext(null);

// linesLeft counts an indented value's lines down, and stops once over.
function linesLeft(value, left) {
  if (value === null || typeof value !== "object") return left - 1;
  const items = Object.values(value);
  let rest = left - (items.length ? 2 : 1);
  for (let index = 0; index < items.length && rest >= 0; index += 1) rest = linesLeft(items[index], rest);
  return rest;
}

function Scalar({ value }) {
  const kind = value === null ? "null" : typeof value;
  return <span className={`json-${kind}`}>{kind === "string" ? JSON.stringify(value) : String(value)}</span>;
}

// Node is one value: a scalar, or an object or array that opens and closes.
// A long one starts closed, with its size and first keys on the line. A closed
// one draws nothing inside, so a poll costs only what is on screen.
function Node({ name, value }) {
  const all = useContext(JsonAll);
  const [open, setOpen] = useState(() => all ? all.open : linesLeft(value, shortLines) >= 0);
  useEffect(() => { if (all) setOpen(all.open); }, [all]);
  const label = name === undefined ? null : <span className="json-key">{name}: </span>;
  if (value === null || typeof value !== "object" || !Object.keys(value).length) {
    return <div className="json-leaf">{label}{value !== null && typeof value === "object" ? (Array.isArray(value) ? "[]" : "{}") : <Scalar value={value} />}</div>;
  }
  const list = Array.isArray(value);
  const keys = Object.keys(value);
  const summary = list ? `${keys.length} ${keys.length === 1 ? "item" : "items"}`
    : `${keys.length} ${keys.length === 1 ? "key" : "keys"}: ${keys.slice(0, 4).join(", ")}${keys.length > 4 ? ", …" : ""}`;
  return <details className="json-node" open={open} onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>{label}<span className="json-brace">{list ? "[ ]" : "{ }"}</span> <span className="json-summary">{summary}</span></summary>
    {open && <div className="json-children">
      {keys.slice(0, maxEntries).map(key => <Node key={key} name={list ? undefined : key} value={value[key]} />)}
      {keys.length > maxEntries && <div className="json-summary">{keys.length - maxEntries} more in the raw text</div>}
    </div>}
  </details>;
}

export function JsonTree({ value }) {
  return <div className="json-tree"><Node value={value} /></div>;
}
