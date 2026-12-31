import React, { useEffect, useRef, useState } from "react";
import { GitMerge, LoaderCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";

const fields = job => ({ can_merge: job.can_merge, merge_state: job.merge_state, head_sha: job.head_sha, approved_by: job.approved_by });
const capitalize = text => text.charAt(0).toUpperCase() + text.slice(1);

// A hold that only the confidence step put on ends with the marker that the
// factory's confidence script adds to the review. A further hold follows it.
const confidenceHoldOnly = /\[Held by Merge Confidence[^\]]*\]$/;

// mergeNote says where a job's pull request stands, when that needs words
// beyond the button.
function mergeNote({ can_merge: canMerge, merge_state: state, approved_by: approvedBy }, holdShown) {
  if (state === "merged") return "Merged";
  const waiting = state === "waiting for CI";
  if (holdShown && confidenceHoldOnly.test(state)) return approvedBy ? `Approved by ${approvedBy}` : "";
  if (approvedBy) return waiting ? `Approved by ${approvedBy}, waiting for CI` : `Approved by ${approvedBy}. ${capitalize(state)}`;
  if (state === "ready" || (waiting && canMerge)) return "";
  return capitalize(state);
}

// MergeAction is a job's Merge button with an in-page confirmation. The server
// says whether the pull request can merge and why not.
export function MergeAction({ ticket, canRun, holdShown, onDone, onSignedOut }) {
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
  useEffect(() => { setSent(null); setConfirming(null); }, [ticket.can_merge, ticket.merge_state, ticket.head_sha, ticket.approved_by]);
  const job = { ...ticket, ...sent };
  if (!job.merge_state) return null;
  const state = job.merge_state;
  const offered = canRun && job.can_merge && !!job.head_sha;
  const label = state.startsWith("held: ") ? "Approve and merge" : state === "waiting for CI" ? "Merge when CI passes" : "Merge";
  const note = mergeNote(job, holdShown);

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
    {note && <span className="merge-note" role="status">{note}</span>}
    {offered && !confirming && <Button ref={trigger} size="sm" onClick={() => { setError(""); setConfirming({ head_sha: job.head_sha, merge_state: job.merge_state }); }}><GitMerge className="size-3.5" aria-hidden="true" />{label}</Button>}
    {confirming && <div ref={confirmation} tabIndex={-1} className="merge-confirm" role="group" aria-label={`Merge pull request #${ticket.pr_number}?`}>
      <p>Merge pull request #{ticket.pr_number} <strong>{ticket.title || ticket.id}</strong> into {ticket.base_branch ? <code>{ticket.base_branch}</code> : "the default branch"}?</p>
      <Button size="sm" onClick={merge} disabled={busy} aria-busy={busy || undefined}>
        {busy && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
        {busy ? "Sending" : `Confirm: ${label.toLowerCase()}`}
      </Button>
      <Button variant="outline" size="sm" onClick={() => { cancelled.current = true; setConfirming(null); }} disabled={busy}>Cancel</Button>
    </div>}
    {error && <p className="form-error" role="alert">{error}</p>}
  </div>;
}
