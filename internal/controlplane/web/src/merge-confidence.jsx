import React from "react";
import { ChevronRight, CircleCheck, CircleDashed, CirclePause, CircleX, GitMerge, TriangleAlert } from "lucide-react";
import { MarkdownText } from "./markdown.jsx";
import "./merge-confidence.css";

const axes = [
  ["blast_radius", "Blast radius"],
  ["performance", "Performance"],
  ["security", "Security"],
  ["drift", "Drift from Specification"],
  ["reversibility", "Reversibility"],
];
const statuses = { ok: ["OK", CircleCheck], caution: ["Caution", TriangleAlert], critical: ["Critical", CircleX] };
const bands = { low: "Low", medium: "Medium", high: "High" };

// readableConfidence says whether an assessment has everything the card shows.
// Anything else is shown as unreadable, never as a result.
export function readableConfidence(confidence) {
  const percent = confidence?.confidence_pct;
  return typeof percent === "number" && percent >= 0 && percent <= 100 && Object.hasOwn(bands, confidence.band)
    && typeof confidence.hold === "boolean" && axes.every(([key]) => Object.hasOwn(statuses, confidence.axes?.[key]?.status ?? ""));
}

function holdReason(confidence) {
  const critical = axes.filter(([key]) => confidence.axes[key].status === "critical").map(([, label]) => label);
  return critical.length ? `${critical.join(" and ")} ${critical.length > 1 ? "are" : "is"} critical` : "the confidence step asked for it";
}

// A confidence table that an agent also wrote into its text: a marked block, or
// a "merge confidence" heading with the Check, Status, Summary table.
const markedReport = /<!--\s*[\w-]*:?merge-confidence:start\s*-->[\s\S]*?<!--\s*[\w-]*:?merge-confidence:end\s*-->/gi;
const tableReport = /^#{1,6}[^\n]*merge confidence[^\n]*\n(?:[ \t]*\n)*\|\s*Check\s*\|\s*Status\s*\|\s*Summary\s*\|[^\n]*(?:\n\|[^\n]*)+(?:(?:\n[ \t]*)+Reviewed commit:[^\n]*)?/gim;

// withoutConfidenceReport drops that copy, for a page that shows the card.
// The copy's "Reviewed commit" line stays: the card has no commit of its own.
export function withoutConfidenceReport(text) {
  const keepCommit = copy => copy.match(/^Reviewed commit:.*$/m)?.[0] ?? "";
  return text.replace(markedReport, keepCommit).replace(tableReport, keepCommit).trim();
}

// status is the panel's one-word answer to "where does this merge stand?".
function status(mergeState, hold, assessed) {
  if (mergeState === "merged") return ["done", "Merged", GitMerge];
  if (hold || mergeState.startsWith("held: ")) return ["held", "Held", CirclePause];
  if (mergeState.startsWith("cannot merge")) return ["held", "Cannot merge", CircleX];
  if (mergeState === "waiting for CI") return ["pending", "Waiting for CI", CircleDashed];
  if (!assessed) return ["pending", mergeState ? "Not assessed" : "No result", CircleDashed];
  return ["clear", "Not held", CircleCheck];
}

// Review findings longer than this start closed.
const longFindings = 600;

// A check's sentence names code in backticks; it shows as code.
const inlineCode = text => String(text).split(/`([^`]+)`/).map((part, index) => index % 2 ? <code key={index}>{part}</code> : part);

// MergePanel is where a job's pull request is decided: a card with the overall
// result, the review's open problems and the Merge button, above the five
// checks of Merge Confidence. `earlier` is an earlier attempt's assessment that
// still applies, `expected` says an assessment should be here, and `ci` is a line for
// the pull request's checks at the top of the card.
export function MergePanel({ confidence, earlier, expected, fromText, reading, mergeState = "", ci, children }) {
  const current = readableConfidence(confidence) ? confidence : null;
  const carried = !confidence && readableConfidence(earlier) ? earlier : null;
  const unreadable = !current && !carried && !!(confidence || earlier);
  if (!current && !carried && !unreadable && !expected && !mergeState && !ci) return null;
  // The checks of the stored assessment, or else those the text states.
  const checks = current || fromText;
  const percent = current ? current.confidence_pct : fromText?.percent;
  const band = current ? current.band : fromText?.band;
  const summary = fromText
    ? `${percent == null ? "" : `${percent}% · `}${fromText.hold ? "Held for human review" : "Not held for human review"}, says the pull request.`
    : reading ? "Reading Merge Confidence from the pull request."
    : current
    ? `${current.confidence_pct}% · ${current.hold ? `Held for human review: ${holdReason(current)}` : "Not held for human review"}.`
    : carried ? carried.hold ? `Held for human review by the confidence step of an earlier attempt: ${holdReason(carried)}.`
      : "Not held for human review by the confidence step of an earlier attempt."
      : unreadable ? "Merge Confidence could not be read. This change has not been assessed."
        : expected ? "Merge Confidence is missing. This change has not been assessed." : "";
  const [tone, word, Icon] = status(mergeState, checks?.hold || carried?.hold || unreadable, checks || carried);
  const attention = checks ? axes.filter(([key]) => checks.axes[key].status !== "ok").length : 0;
  return <section className="merge-panel" data-tone={tone} data-band={band || undefined} aria-labelledby="job-merge-panel">
    <div className="merge-card">
      <h2 id="job-merge-panel" className="merge-panel-status"><Icon className="size-4" aria-hidden="true" />{word}<span className="sr-only">: merge status</span></h2>
      {ci}
      {summary && <div className="merge-card-head">
        <p className="merge-confidence-overall">{summary}</p>
        {band && <span className="merge-badge" data-level={band === "high" ? "ok" : band === "medium" ? "caution" : "critical"}>{bands[band]} confidence</span>}
      </div>}
      {fromText && <p className="merge-source">From the pull request text{fromText.at && <>, last changed <time dateTime={fromText.at}>{new Date(fromText.at).toLocaleString()}</time></>}. Machinist has not checked it.</p>}
      {children}
    </div>
    {checks && <details className="merge-confidence" open>
      <summary>
        <span className="merge-confidence-title">
          <h3>Merge confidence</h3>
          <span>{attention === 0 ? "All checks passed" : attention === 1 ? "1 check needs review" : `${attention} checks need review`}</span>
        </span>
        <span className="merge-squares" aria-hidden="true">{axes.map(([key]) => <span key={key} data-level={checks.axes[key].status} />)}</span>
        <ChevronRight className="size-4 merge-chevron" aria-hidden="true" />
      </summary>
      <ul role="list">{axes.map(([key, label]) => {
        const axis = checks.axes[key];
        const [name, StatusIcon] = statuses[axis.status];
        return <li key={key} data-level={axis.status}>
          <StatusIcon className="size-4 merge-check-icon" aria-hidden="true" />
          <h4>{label}</h4>
          <span className="merge-badge" data-level={axis.status}>{name}</span>
          {axis.reason && <p>{inlineCode(axis.reason)}</p>}
        </li>;
      })}</ul>
    </details>}
    {fromText?.review && <details className="merge-findings" open={fromText.review.length <= longFindings}>
      <summary>Review findings</summary>
      <MarkdownText text={fromText.review} />
    </details>}
  </section>;
}
