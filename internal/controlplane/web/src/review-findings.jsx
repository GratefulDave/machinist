import React from "react";
import { ChevronRight, ShieldAlert } from "lucide-react";
import { Blocks, RunText } from "./run-text.jsx";

export const findingVerdicts = {
  accepted: "Accepted",
  approve: "Accepted",
  approved: "Accepted",
  revision_needed: "Changes requested",
  request_changes: "Changes requested",
  changes_requested: "Changes requested",
  human_decision_needed: "Needs human decision",
};

const normalizedVerdicts = {
  accepted: "accepted",
  approve: "accepted",
  approved: "accepted",
  revision_needed: "revision_needed",
  request_changes: "revision_needed",
  changes_requested: "revision_needed",
  human_decision_needed: "human_decision_needed",
};

export function normalizeVerdict(verdict) {
  if (typeof verdict !== "string") return "";
  const key = verdict.trim().toLowerCase().replace(/[\s-]+/g, "_");
  return normalizedVerdicts[key] || key;
}

export function formatVerdictLabel(verdict) {
  const key = normalizeVerdict(verdict);
  if (!key) return "";
  return findingVerdicts[key] || key.replace(/_/g, " ").replace(/^./, ch => ch.toUpperCase());
}

// partitionFindings splits structured findings into open (!addressed) and
// addressed (addressed === true) lists, dropping empty entries.
export function partitionFindings(findings = []) {
  const open = [];
  const addressed = [];
  for (const item of Array.isArray(findings) ? findings : []) {
    if (!item || typeof item !== "object") continue;
    const text = String(item.text ?? "");
    const file = typeof item.file === "string" ? item.file.trim() : "";
    if (!text.trim() && !file) continue;
    const normalized = {
      file,
      line: Number.isInteger(item.line) && item.line > 0 ? item.line : 0,
      text,
      addressed: item.addressed === true,
      ...(typeof item.unambiguous === "boolean" ? { unambiguous: item.unambiguous } : {}),
    };
    if (normalized.addressed) addressed.push(normalized);
    else open.push(normalized);
  }
  return { open, addressed };
}

function parseListItemFinding(raw) {
  let body = raw.trim();
  const checked = /^\[([xX ])\]\s+/.exec(body);
  let addressed = false;
  if (checked) {
    addressed = checked[1].toLowerCase() === "x";
    body = body.slice(checked[0].length).trim();
  }
  if (/(?:—|-|\()\s*\*{0,2}addressed\*{0,2}\.?\)?\s*$/i.test(body)) {
    addressed = true;
  }
  let file = "";
  let line = 0;
  const loc = /^(?:`([^`\s:]+(?:\.[A-Za-z0-9_-]+|\/[^`\s:]+))(?::(\d+))?`|([A-Za-z0-9_./-]+\.[A-Za-z0-9_-]+)(?::(\d+))?)(?:\s*(?:—|–|-|:)\s*|\s+)/.exec(body);
  if (loc) {
    const candidate = loc[1] || loc[3] || "";
    const hasPathOrExt = candidate.includes("/") || /\.[A-Za-z0-9]{1,10}$/.test(candidate);
    if (hasPathOrExt) {
      file = candidate;
      line = Number(loc[2] || loc[4] || 0) || 0;
      body = body.slice(loc[0].length).trim();
    }
  }
  return {
    file,
    line,
    text: body,
    addressed,
  };
}

// parsePRReviewFindings extracts verdict, summary, and open/addressed findings
// from PR review markdown (e.g. reviewText(pr.body)).
export function parsePRReviewFindings(prReview = "") {
  const source = typeof prReview === "string" ? prReview.trim() : "";
  if (!source) return null;
  const lines = source.split(/\r?\n/);

  let verdict = "";
  for (const line of lines) {
    const match = /^(?:[-*]\s*)?\*{0,2}verdict:?\*{0,2}:?\s*`?([a-z][a-z_\s-]*?)`?\s*$/i.exec(line.trim());
    if (match) {
      verdict = normalizeVerdict(match[1]);
      break;
    }
  }

  let summary = "";
  for (const line of lines) {
    const match = /^(?:[-*]\s*)?\*{0,2}summary:?\*{0,2}:?\s*(.+)$/i.exec(line.trim());
    if (match) {
      summary = match[1].trim();
      break;
    }
  }

  const at = lines.findIndex(line => /finding/i.test(line) && /(?::\*{0,2}|^#{1,6}\s+.*)\s*$/.test(line.trim()));
  const items = [];
  if (at >= 0) {
    let baseIndent = null;
    let current = null;
    for (const line of lines.slice(at + 1)) {
      if (/^#{1,6}\s/.test(line.trim())) break;
      const item = /^(\s*)(?:[-*]|\d+[.)])\s+(.*)$/.exec(line);
      if (item) {
        if (baseIndent === null) baseIndent = item[1].length;
        if (item[1].length === baseIndent) {
          if (current) items.push(current);
          current = item[2];
        } else if (item[1].length < baseIndent) {
          break;
        } else if (current !== null) {
          current += `\n${line.slice(Math.min(baseIndent + 2, line.length))}`;
        }
      } else if (line.trim() && !/^\s/.test(line)) {
        break;
      } else if (current !== null) {
        current += line.trim() ? `\n${line.slice(Math.min((baseIndent ?? 0) + 2, line.length))}` : "\n";
      }
    }
    if (current) items.push(current);
  }

  const { open, addressed } = partitionFindings(items.map(parseListItemFinding));
  if (!verdict && !summary && !open.length && !addressed.length) {
    return null;
  }
  return {
    source: "pr_text",
    round: null,
    verdict,
    head: "",
    summary,
    open,
    addressed,
  };
}

// latestReviewFindings is the single authoritative helper deriving open and
// addressed findings in strict priority order:
//   1. Latest structured review round from executions[0]?.rounds
//   2. detail.review (latest review stored on the ticket)
//   3. Parsed findings from PR review markdown (reviewText(text.body))
export function latestReviewFindings({ rounds = [], review = null, prReview = "" } = {}) {
  const list = Array.isArray(rounds) ? rounds.filter(item => item && typeof item === "object") : [];
  if (list.length > 0) {
    const latest = list[list.length - 1];
    const { open, addressed } = partitionFindings(latest.findings);
    return {
      source: "round",
      round: Number.isSafeInteger(latest.round) && latest.round > 0 ? latest.round : null,
      verdict: normalizeVerdict(latest.verdict),
      head: typeof latest.head === "string" ? latest.head : "",
      summary: typeof latest.summary === "string" ? latest.summary : "",
      open,
      addressed,
    };
  }
  if (review && typeof review === "object") {
    const { open, addressed } = partitionFindings(review.findings);
    return {
      source: "review",
      round: Number.isSafeInteger(review.round) && review.round > 0 ? review.round : null,
      verdict: normalizeVerdict(review.verdict),
      head: typeof review.head === "string" ? review.head : "",
      summary: typeof review.summary === "string" ? review.summary : "",
      open,
      addressed,
    };
  }
  return parsePRReviewFindings(prReview);
}

// extractOpenFindings returns open findings from rounds, a review object, or
// PR review markdown.
export function extractOpenFindings(input) {
  if (Array.isArray(input)) {
    return latestReviewFindings({ rounds: input })?.open || [];
  }
  if (typeof input === "string") {
    return parsePRReviewFindings(input)?.open || [];
  }
  if (input && typeof input === "object") {
    if ("rounds" in input || "review" in input || "prReview" in input) {
      return latestReviewFindings(input)?.open || [];
    }
    return latestReviewFindings({ review: input })?.open || [];
  }
  return [];
}

// shouldShowOpenFindings reports whether the standalone Open Findings panel
// should render (hidden when accepted with 0 open findings).
export function shouldShowOpenFindings(data) {
  if (!data) return false;
  if (data.open.length > 0) return true;
  if (data.verdict && data.verdict !== "accepted" && (data.summary || data.addressed.length > 0)) return true;
  return false;
}

export function FindingList({ findings, label, showStatus = true }) {
  if (!findings?.length) return null;
  return <ol role="list" aria-label={label} className="finding-cards">
    {findings.map((finding, index) => {
      const location = finding.file ? `${finding.file}${finding.line > 0 ? `:${finding.line}` : ""}` : "";
      const isAddressed = finding.addressed === true;
      return <li key={index} className={`finding-card${isAddressed ? " finding-card-addressed" : ""}`} data-status={isAddressed ? "addressed" : "open"}>
        <div className="finding-card-head">
          <span className="finding-index">#{index + 1}</span>
          {location && <code className="finding-location" title={location}>{location}</code>}
          <span className="finding-badges">
            {typeof finding.unambiguous === "boolean" && (
              <span className={`finding-badge${finding.unambiguous ? " finding-badge-actionable" : " finding-badge-decision"}`}>
                {finding.unambiguous ? "Actionable" : "Needs human decision"}
              </span>
            )}
            {showStatus && (
              <span className={`finding-pill${isAddressed ? " finding-pill-addressed" : " finding-pill-open"}`}>
                {isAddressed ? "Addressed" : "Open"}
              </span>
            )}
          </span>
        </div>
        {finding.text && <Blocks text={finding.text} className="prose finding-body" />}
      </li>;
    })}
  </ol>;
}

export function AddressedDisclosure({ findings, label = "Addressed findings" }) {
  if (!findings?.length) return null;
  return <details className="open-findings-addressed">
    <summary className="open-findings-addressed-summary">
      <ChevronRight className="open-findings-chevron size-3.5 shrink-0" aria-hidden="true" />
      <span>Addressed ({findings.length})</span>
    </summary>
    <div className="open-findings-addressed-body">
      <FindingList findings={findings} label={label} showStatus />
    </div>
  </details>;
}

export function OpenFindingsPanel({ data, id = "open-findings-title", title = "Open findings", className = "", emptyText = "" }) {
  if (!data) return null;
  const openCount = data.open.length;
  const verdictLabel = formatVerdictLabel(data.verdict);
  const headShort = data.head ? data.head.slice(0, 12) : "";
  const metaParts = [
    data.round ? `Round ${data.round}` : "",
    verdictLabel,
    headShort,
  ].filter(Boolean);
  const tone = data.verdict === "human_decision_needed" ? "decision" : openCount > 0 ? "open" : "note";
  return <section className={`panel open-findings-panel ${className}`.trim()} data-tone={tone} data-source={data.source} aria-labelledby={id}>
    <div className="open-findings-head">
      <h2 id={id} className="label open-findings-title">
        <ShieldAlert className="size-4 shrink-0" aria-hidden="true" />
        <span>{title}</span>
        <span className={`finding-pill${openCount > 0 ? " finding-pill-open" : " finding-pill-addressed"}`}>
          {openCount} open
        </span>
      </h2>
      {metaParts.length > 0 && <span className="open-findings-meta">
        {data.round && <span>Round {data.round}</span>}
        {data.round && (verdictLabel || headShort) && <span aria-hidden="true"> · </span>}
        {verdictLabel && <span>{verdictLabel}</span>}
        {verdictLabel && headShort && <span aria-hidden="true"> · </span>}
        {headShort && <code title={data.head}>{headShort}</code>}
      </span>}
      {data.source === "pr_text" && <span className="open-findings-source">From PR review</span>}
    </div>
    {data.summary && <RunText text={data.summary} className="prose open-findings-summary" />}
    {openCount > 0
      ? <FindingList findings={data.open} label="Open findings" showStatus />
      : emptyText && <p className="prose open-findings-empty">{emptyText}</p>}
    <AddressedDisclosure findings={data.addressed} label="Addressed findings" />
  </section>;
}
