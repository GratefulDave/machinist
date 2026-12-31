import React, { useEffect, useRef, useState } from "react";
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

// A check's sentence names code in backticks; it shows as code.
const inlineCode = text => String(text).split(/`([^`]+)`/).map((part, index) => index % 2 ? <code key={index}>{part}</code> : part);

// The checks that need review come first.
const urgency = { critical: 0, caution: 1, ok: 2 };

// One check: its sentence stops at four lines, and on a phone a passed check
// shows only its name and result until it is tapped.
function Check({ label, axis }) {
  const [open, setOpen] = useState(false);
  const [clipped, setClipped] = useState(false);
  const sentence = useRef(null);
  useEffect(() => {
    const measure = () => { const node = sentence.current; if (node && !open) setClipped(node.scrollHeight > node.clientHeight + 1); };
    measure();
    window.addEventListener("resize", measure);
    return () => window.removeEventListener("resize", measure);
  }, [open, axis.reason]);
  const [name, StatusIcon] = statuses[axis.status];
  return <li data-level={axis.status} data-open={open || undefined}>
    <StatusIcon className="size-4 merge-check-icon" aria-hidden="true" />
    <h4><button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>{label}</button></h4>
    <span className="merge-badge" data-level={axis.status}>{name}</span>
    {axis.reason && <p ref={sentence}>{inlineCode(axis.reason)}</p>}
    {(clipped || open) && <button type="button" className="merge-more" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Show less" : "Show more"}</button>}
  </li>;
}

// findingsLine says how many findings a review lists, and how it sums them up.
export function findingsLine(review) {
  const lines = review.split("\n");
  const at = lines.findIndex(line => /finding/i.test(line) && /:(\*\*)?\s*$/.test(line));
  let count = 0;
  let indent = null;
  for (const line of at < 0 ? [] : lines.slice(at + 1)) {
    const item = /^(\s*)(?:[-*]|\d+[.)])\s/.exec(line);
    if (item) {
      indent ??= item[1].length;
      if (item[1].length === indent) count += 1;
      else if (item[1].length < indent) break;
    } else if (line.trim() && !/^\s/.test(line)) break;
  }
  const summed = /\*\*Summary:?\*\*:?\s*(.+)/.exec(review)?.[1] ?? lines.find(line => line.trim()) ?? "";
  return { count, first: summed.replace(/[*`]/g, "").replace(/^\s*-\s*/, "").trim() };
}

const verdicts = { accepted: "Approved", approve: "Approved", approved: "Approved", revision_needed: "Changes requested", request_changes: "Changes requested", changes_requested: "Changes requested", human_decision_needed: "Needs your decision" };

// plainVerdicts says a review's "Verdict: code_word" line in words.
export const plainVerdicts = review => review.replace(/(\*\*)?verdict:?(\*\*)?:?[ \t]*`?\b([a-z]+(?:[_-][a-z]+)*)\b`?(?=[ \t]*(?:[.;,(]|$))/gim, (_, a, b, code) => {
  const word = code.toLowerCase().replace(/-/g, "_");
  return verdicts[word] || word.replace(/_/g, " ").replace(/^./, first => first.toUpperCase());
});

// MergePanel is where a job's pull request is decided: a card with the overall
// result, the review's open problems and the Merge button, above the five
// checks of Merge Confidence. `earlier` is an earlier attempt's assessment that
// still applies, `expected` says an assessment should be here, and `ci` is a line for
// the pull request's checks at the top of the card.
// `decision`, when the job asks its owner, leads the panel and stands in for its
// status heading and buttons.
export function MergePanel({ confidence, earlier, expected, fromText, reading, review, mergeState = "", ci, decision, waits, children }) {
  const [findings, setFindings] = useState(false);
  const current = readableConfidence(confidence) ? confidence : null;
  const carried = !confidence && readableConfidence(earlier) ? earlier : null;
  const unreadable = !current && !carried && !!(confidence || earlier);
  if (!current && !carried && !unreadable && !expected && !mergeState && !ci && !decision) return null;
  // The checks of the stored assessment, or else those the text states.
  const checks = current || fromText;
  const percent = current ? current.confidence_pct : fromText?.percent;
  const band = current ? current.band : fromText?.band;
  const assessed = fromText
    ? `${percent == null ? "" : `${percent}% · `}${fromText.hold ? "Held for human review" : "Not held for human review"}`
    : reading ? "Reading Merge Confidence from the pull request."
    : current
    ? `${current.confidence_pct}% · ${current.hold ? `Held for human review: ${holdReason(current)}` : "Not held for human review"}.`
    : carried ? carried.hold ? `Held for human review by the confidence step of an earlier attempt: ${holdReason(carried)}.`
      : "Not held for human review by the confidence step of an earlier attempt."
      : unreadable ? "Merge Confidence could not be read. This change has not been assessed."
        : expected ? "Merge Confidence is missing. This change has not been assessed." : "";
  const [tone, word, Icon] = status(mergeState, checks?.hold || carried?.hold || unreadable, checks || carried);
  // Machinist can hold a change that its assessment or the text calls clear.
  const heldHere = !!checks && !checks.hold && mergeState.startsWith("held: ");
  const summary = heldHere ? `${percent == null ? "" : `${percent}% · `}Held for human review` : assessed;
  const attention = checks ? axes.filter(([key]) => checks.axes[key].status !== "ok").length : 0;
  // The line beside the icon already says whether it is held.
  const said = !!checks && (word === "Held" || word === "Not held");
  // Beside a job that waits for its owner, "not held" would contradict it.
  const scored = waits && (!!checks || percent != null);
  const shownReview = plainVerdicts(review || "");
  const line = shownReview ? findingsLine(shownReview) : null;
  return <section className="merge-panel" data-tone={tone} data-band={band || undefined} aria-labelledby={decision ? "decision-title" : "job-merge-panel"} data-decision={decision ? "" : undefined}>
    <div className="merge-card">
      {decision || <h2 id="job-merge-panel" className="merge-panel-status"><Icon className="size-4" aria-hidden="true" /><span className={said ? "sr-only" : undefined}>{word}</span><span className="sr-only">: merge status</span></h2>}
      {ci}
      {summary && <div className="merge-card-head">
        <p className="merge-confidence-overall">{scored ? `Merge Confidence${percent == null ? "" : ` ${percent}%`}` : summary}</p>
        {band && <span className="merge-badge" data-level={band === "high" ? "ok" : band === "medium" ? "caution" : "critical"}>{bands[band]} confidence</span>}
        {checks && !waits && <>
          <span className="merge-squares" aria-hidden="true">{axes.map(([key]) => <span key={key} data-level={checks.axes[key].status} />)}</span>
          <span className="sr-only">{attention === 0 ? "All checks passed" : attention === 1 ? "1 check needs review" : `${attention} checks need review`}</span>
        </>}
      </div>}
      {children}
      {fromText && <p className="merge-source">From the pull request text{fromText.at && <>, last changed <time dateTime={fromText.at}>{new Date(fromText.at).toLocaleString()}</time></>}. Machinist has not checked it.{heldHere && !waits && " The text itself says it is not held."}</p>}
    </div>
    {(checks || line) && <div className="merge-confidence">
      <ul role="list" aria-label="Merge confidence">
        {checks && axes.toSorted(([a], [b]) => urgency[checks.axes[a].status] - urgency[checks.axes[b].status])
          .map(([key, label]) => <Check key={key} label={label} axis={checks.axes[key]} />)}
        {line && <li className="merge-findings">
          <h4><button type="button" aria-expanded={findings} onClick={() => setFindings(!findings)}>Review findings{line.count > 0 && ` (${line.count})`}</button></h4>
          <ChevronRight className="size-4 merge-chevron" aria-hidden="true" />
          <p>{line.first}</p>
        </li>}
      </ul>
      {line && <div className="merge-findings-body" hidden={!findings}><MarkdownText text={shownReview} /></div>}
    </div>}
  </section>;
}
