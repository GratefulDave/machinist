import React from "react";

const maxEntries = 300;

function Scalar({ value }) {
  const kind = value === null ? "null" : typeof value;
  return <span className={`json-${kind}`}>{kind === "string" ? JSON.stringify(value) : String(value)}</span>;
}

// Node is one value: a scalar, or an object or array that opens and closes.
// A long one starts closed, with its size and first keys on the line.
function Node({ name, value }) {
  const label = name === undefined ? null : <span className="json-key">{name}: </span>;
  if (value === null || typeof value !== "object" || !Object.keys(value).length) {
    return <div className="json-leaf">{label}{value !== null && typeof value === "object" ? (Array.isArray(value) ? "[]" : "{}") : <Scalar value={value} />}</div>;
  }
  const list = Array.isArray(value);
  const keys = Object.keys(value);
  const summary = list ? `${keys.length} ${keys.length === 1 ? "item" : "items"}`
    : `${keys.length} ${keys.length === 1 ? "key" : "keys"}: ${keys.slice(0, 4).join(", ")}${keys.length > 4 ? ", …" : ""}`;
  return <details className="json-node" open={JSON.stringify(value, null, 2).split("\n").length <= 20}>
    <summary>{label}<span className="json-brace">{list ? "[ ]" : "{ }"}</span> <span className="json-summary">{summary}</span></summary>
    <div className="json-children">
      {keys.slice(0, maxEntries).map(key => <Node key={key} name={list ? undefined : key} value={value[key]} />)}
      {keys.length > maxEntries && <div className="json-summary">{keys.length - maxEntries} more in the raw text</div>}
    </div>
  </details>;
}

export function JsonTree({ value }) {
  return <div className="json-tree"><Node value={value} /></div>;
}
