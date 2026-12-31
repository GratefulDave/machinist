import React, { useEffect, useRef, useState } from "react";
import { ArrowUpRight, GitMerge, LoaderCircle, TriangleAlert } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";
import { jobHref } from "./routes.js";

const fields = job => ({ can_merge: job.can_merge, merge_state: job.merge_state, head_sha: job.head_sha, approved_by: job.approved_by });
const capitalize = text => text.charAt(0).toUpperCase() + text.slice(1);

// The factory's confidence script ends the review's summary with this marker.
const marker = "[Held by Merge Confidence: critical risk axis detected.]";
const needsDecision = /^the review needs a person's decision(?::|$)/;

// holdText reads a "held: ..." state: what the review found, and any other
// hold. holdShown says the page already gives the confidence hold.
function holdText(state, holdShown) {
  let reason = state.slice("held: ".length);
  const at = reason.indexOf(marker);
  const marked = at >= 0;
  let other = "";
  if (marked) {
    other = reason.slice(at + marker.length).replace(/^; /, "");
    reason = reason.slice(0, at);
  }
  reason = reason.trim();
  const review = needsDecision.test(reason);
  const problems = review ? reason.replace(needsDecision, "").trim() : "";
  if (problems) return { problems, held: other };
  const percent = /^(Merge Confidence is \d+%|\d+% \((Low|Medium|High)\))$/.test(reason);
  // Without the marker, only a percent the page already gives is left out.
  if (!(review && marked) && !(percent && (marked || holdShown))) return { problems: "", held: state.slice("held: ".length) };
  return { problems: "", held: [holdShown ? "" : "Merge Confidence found a critical risk", other].filter(Boolean).join("; ") };
}

// mergeNote says where a job's pull request stands, when that needs words
// beyond the button and the review's problems.
function mergeNote({ can_merge: canMerge, merge_state: state, approved_by: approvedBy }, held) {
  if (state === "merged") return "Merged";
  const waiting = state === "waiting for CI";
  if (approvedBy && waiting) return `Approved by ${approvedBy}, waiting for CI`;
  const stands = state.startsWith("held: ") ? held && `Held: ${held}` : state === "ready" || (waiting && canMerge) ? "" : capitalize(state);
  return [approvedBy && `Approved by ${approvedBy}`, stands].filter(Boolean).join(". ");
}

// MergeAction is a job's Merge button with an in-page confirmation. The server
// says whether the pull request can merge and why not.
// `unassessed` says Merge Confidence should be here and is not, and
// `reviewHref` is the pull request to read first.
export function MergeAction({ ticket, canRun, holdShown, unassessed, fromText, reviewHref, compact, bare, into, quiet, headed, onDone, onSignedOut }) {
  const [sent, setSent] = useState(null);
  const [confirming, setConfirming] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const confirmation = useRef(null);
  const trigger = useRef(null);
  const cancelled = useRef(false);
  // Focus follows the question in, and back to the button after Cancel.
  useEffect(() => {
    if (confirming) confirmation.current?.focus();
    else if (cancelled.current) trigger.current?.focus();
    cancelled.current = false;
  }, [confirming]);
  // Newer job data replaces what the last request answered, and withdraws a
  // confirmation asked about what it no longer shows.
  useEffect(() => { setSent(null); setConfirming(null); }, [ticket.can_merge, ticket.merge_state, ticket.head_sha, ticket.approved_by, unassessed]);
  const job = { ...ticket, ...sent };
  const state = job.merge_state || "";
  const offered = canRun && job.can_merge && !!job.head_sha;
  const waiting = state === "waiting for CI";
  const label = unassessed && !fromText ? `Merge without assessment${waiting ? " when CI passes" : ""}`
    : state.startsWith("held: ") ? "Approve and merge" : waiting ? "Merge when CI passes" : "Merge";
  const named = into ? `${unassessed && !fromText ? "Merge without assessment" : "Approve and merge"} into ${into}` : label;
  // A held or unassessed pull request is read before it is merged.
  const reviewFirst = !into && (unassessed || state.startsWith("held: "));
  const review = reviewHref && <Button asChild size="sm" variant={reviewFirst ? "default" : "outline"}>
    <a href={reviewHref} target="_blank" rel="noopener noreferrer">Review PR #{ticket.pr_number}<ArrowUpRight className="size-3.5" aria-hidden="true" /></a>
  </Button>;
  if (!state) return review ? <div className="merge-action"><div className="merge-buttons">{review}</div></div> : null;
  const look = unassessed ? { variant: "outline", className: "merge-unassessed" } : { variant: quiet || (reviewFirst && review) ? "outline" : "default" };
  const Mark = unassessed ? TriangleAlert : GitMerge;
  const { problems, held } = state.startsWith("held: ") ? holdText(state, holdShown) : { problems: "", held: "" };
  const note = mergeNote(job, held);

  async function merge() {
    setBusy(true);
    setError("");
    try {
      // What the person was shown when they asked, so that a later push or a
      // hold they did not see is refused.
      const answer = await api(`/machinist/jobs/${encodeURIComponent(ticket.id)}/merge`, { method: "POST", body: confirming });
      setSent(fields(answer));
      onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) {
        onSignedOut?.();
        return;
      }
      // api throws a plain Error for the server's refusal. Anything else means
      // no answer arrived, so the request may have been accepted.
      const lost = failure.name !== "Error";
      const unanswered = "The connection was lost, so the merge may already have been accepted.";
      setError(lost ? unanswered : failure.message);
      // Either way the pull request may have moved, so read it again.
      try {
        setSent(fields((await api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}`)).ticket));
      } catch {
        if (lost) setError(`${unanswered} Reload the page to see where it stands.`);
      }
      onDone?.();
    } finally {
      setBusy(false);
      setConfirming(null);
    }
  }

  return <div className="merge-action">
    {/* The job page's panel is headed "Merged" already. */}
    {!bare && note && !(headed && note === "Merged") && <span className="merge-note" role="status">{note}</span>}
    {!bare && problems && (compact
      // One line on a card; the job page has the whole text.
      ? <a className="merge-problems-line" href={jobHref(ticket.id)} title={problems}>The review found open problems: {problems}</a>
      : <div className="merge-problems">
        <strong><TriangleAlert className="size-3.5" aria-hidden="true" />The review found open problems:</strong>
        <p>{problems}</p>
      </div>)}
    {(review || (offered && !confirming)) && <div className="merge-buttons">
      {reviewFirst && review}
      {/* A card does not know the assessment unless the server says so, so it
          sends the person to the job page, where the panel decides. */}
      {offered && compact && !ticket.assessed && <Button asChild size="sm" variant="outline"><a href={jobHref(ticket.id)}>Review</a></Button>}
      {offered && !confirming && !(compact && !ticket.assessed) && <Button ref={trigger} size="sm" {...look} onClick={() => { setError(""); setConfirming({ head_sha: job.head_sha, merge_state: job.merge_state }); }}><Mark className="size-3.5" aria-hidden="true" />{named}</Button>}
      {!reviewFirst && review}
    </div>}
    {confirming && <div ref={confirmation} tabIndex={-1} className="merge-confirm" role="group" aria-label={`Merge pull request #${ticket.pr_number}?`}>
      {/* A card cuts the problems to one line, so the question has them in full. */}
      {problems && compact && <p className="merge-problems">{problems}</p>}
      {problems && <p><strong>The review found open problems. Merge anyway?</strong></p>}
      {unassessed && <p><strong>{fromText ? "Merge Confidence here is from the pull request text, which Machinist has not checked. Merge anyway?" : "This change has not been assessed. Merge anyway?"}</strong></p>}
      <p>Merge pull request #{ticket.pr_number} <strong>{ticket.title || ticket.id}</strong> into {ticket.base_branch ? <code>{ticket.base_branch}</code> : "the default branch"}?</p>
      <Button size="sm" {...(unassessed ? look : {})} onClick={merge} disabled={busy} aria-busy={busy || undefined}>
        {busy && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
        {busy ? "Sending" : into ? `Confirm: merge into ${into}` : `Confirm: ${label.toLowerCase()}`}
      </Button>
      <Button variant="outline" size="sm" onClick={() => { cancelled.current = true; setConfirming(null); }} disabled={busy}>Cancel</Button>
    </div>}
    {error && <p className="form-error" role="alert">{error}</p>}
  </div>;
}
