import React, { useEffect, useState } from "react";
import { GitMerge, LoaderCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";

const fields = job => ({ can_merge: job.can_merge, merge_state: job.merge_state, head_sha: job.head_sha, approved_by: job.approved_by });
const capitalize = text => text.charAt(0).toUpperCase() + text.slice(1);

// mergeNote says where a job's pull request stands, when that needs words
// beyond the button.
function mergeNote({ can_merge: canMerge, merge_state: state, approved_by: approvedBy }) {
  if (state === "merged") return "Merged";
  const waiting = state === "waiting for CI";
  if (approvedBy) return waiting ? `Approved by ${approvedBy}, waiting for CI` : `Approved by ${approvedBy}. ${capitalize(state)}`;
  if (state === "ready" || (waiting && canMerge)) return "";
  return capitalize(state);
}

// MergeAction is a job's Merge button with an in-page confirmation. The server
// says whether the pull request can merge and why not.
export function MergeAction({ ticket, canRun, onDone, onSignedOut }) {
  const [sent, setSent] = useState(null);
  const [confirming, setConfirming] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // Newer job data replaces what the last request answered, and withdraws a
  // confirmation asked about what it no longer shows.
  useEffect(() => { setSent(null); setConfirming(""); }, [ticket.can_merge, ticket.merge_state, ticket.head_sha, ticket.approved_by]);
  const job = { ...ticket, ...sent };
  if (!job.merge_state) return null;
  const state = job.merge_state;
  const offered = canRun && job.can_merge && !!job.head_sha;
  const label = state.startsWith("held: ") ? "Approve and merge" : state === "waiting for CI" ? "Merge when CI passes" : "Merge";
  const note = mergeNote(job);

  async function merge() {
    setBusy(true);
    setError("");
    try {
      // The head shown when the person asked, so a later push is refused.
      const answer = await api(`/machinist/jobs/${encodeURIComponent(ticket.id)}/merge`, { method: "POST", body: { head_sha: confirming } });
      setSent(fields(answer));
      onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) {
        onSignedOut?.();
        return;
      }
      setError(failure.message);
      // A refusal often means the pull request moved, so read it again.
      try {
        setSent(fields((await api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}`)).ticket));
      } catch {
        // The refusal above is already shown.
      }
      onDone?.();
    } finally {
      setBusy(false);
      setConfirming("");
    }
  }

  return <div className="merge-action">
    {note && <span className="merge-note" role="status">{note}</span>}
    {offered && !confirming && <Button size="sm" onClick={() => { setError(""); setConfirming(job.head_sha); }}><GitMerge className="size-3.5" aria-hidden="true" />{label}</Button>}
    {confirming && <div className="merge-confirm" role="group" aria-label={`Merge pull request #${ticket.pr_number}?`}>
      <p>Merge pull request #{ticket.pr_number} <strong>{ticket.title || ticket.id}</strong> into {ticket.base_branch ? <code>{ticket.base_branch}</code> : "the default branch"}?</p>
      <Button size="sm" onClick={merge} disabled={busy} aria-busy={busy || undefined}>
        {busy && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
        {busy ? "Sending" : `Confirm: ${label.toLowerCase()}`}
      </Button>
      <Button variant="outline" size="sm" onClick={() => setConfirming("")} disabled={busy}>Cancel</Button>
    </div>}
    {error && <p className="form-error" role="alert">{error}</p>}
  </div>;
}
