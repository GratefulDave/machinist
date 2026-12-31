// Merge Confidence as a pull request's text states it, for a job that has no
// stored assessment. It is only shown: what may merge stays on stored data.
import { useEffect, useState } from "react";
import { api } from "./api.js";
import { settingsCacheGeneration } from "./settings.js";

const rows = { "blast radius": "blast_radius", performance: "performance", security: "security", "drift from spec": "drift", "drift from specification": "drift", reversibility: "reversibility" };

// reviewText is what the text says under Review, a heading or a bold label.
export function reviewText(body) {
  const lines = body.split(/\r?\n/);
  const at = lines.findIndex(line => /^(#{1,4}\s+Review|\*\*Review:?\*\*:?)\s*$/i.test(line));
  if (at < 0) return "";
  const rest = lines.slice(at + 1);
  const end = rest.findIndex(line => /^#{1,4}\s/.test(line));
  return rest.slice(0, end < 0 ? rest.length : end).join("\n").replace(/<!--[\s\S]*?-->/g, "").trim();
}

// textConfidence reads the overall line and the five checks, or null.
export function textConfidence(body = "") {
  const lines = body.split(/\r?\n/);
  const at = lines.findIndex(line => line.startsWith("**Overall:"));
  if (at < 0) return null;
  const axes = {};
  for (const line of lines.slice(at + 1)) {
    if (/^#/.test(line)) break;
    const cells = line.split(/(?<!\\)\|/).slice(1, -1).map(cell => cell.trim().replace(/\\\|/g, "|"));
    const key = rows[cells[0]?.toLowerCase()];
    const status = cells[2]?.toLowerCase();
    if (key && ["ok", "caution", "critical"].includes(status)) axes[key] = { score: cells[1], status, reason: cells.slice(3).join("|") };
  }
  if (Object.keys(axes).length !== 5) return null;
  const overall = lines[at];
  const percent = /(\d{1,3})%\s*\((Low|Medium|High)\)/i.exec(overall);
  return {
    percent: percent ? Number(percent[1]) : null,
    band: percent ? percent[2].toLowerCase() : null,
    hold: /held for human review/i.test(overall),
    axes,
    review: reviewText(body),
  };
}

// A pull request's text is read once per job update and shared by the board and
// the job page.
const texts = new Map();
let textsGeneration = -1;

// usePRText is the pull request's text: undefined before it is asked for, null
// while it is read, then
// { body, updated_at } or { failed }.
export function usePRText(ticket, enabled) {
  const [found, setFound] = useState({ key: "", text: null });
  const key = enabled && ticket?.pr_number ? `${ticket.id}:${ticket.pr_number}:${ticket.updated_at}` : "";
  useEffect(() => {
    if (!key) return undefined;
    if (settingsCacheGeneration() !== textsGeneration) {
      texts.clear();
      textsGeneration = settingsCacheGeneration();
    }
    let current = true;
    setFound({ key, text: null });
    if (!texts.has(key)) {
      texts.set(key, api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}/pr-text`)
        .catch(() => { texts.delete(key); return { failed: true }; }));
    }
    texts.get(key).then(text => { if (current) setFound({ key, text }); });
    return () => { current = false; };
  }, [key, ticket?.id]);
  // undefined: nothing was asked, as when the page is rendered without a browser.
  return found.key === key ? found.text : undefined;
}
