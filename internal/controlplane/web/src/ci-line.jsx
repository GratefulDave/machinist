import { relativeTime, useNow } from "./display.jsx";

// CILine says where the checks of a job's open pull request stand. With
// `list`, it also lists each check.
export function CILine({ ticket, list }) {
  const ci = ticket.ci;
  const now = useNow(list && !!ci);
  if (!ci || ticket.pr_state !== "open") return null;
  // A failed check ends the wait, so a running total counts only passed ones.
  const words = ci.state === "running" ? `running (${ci.passed} of ${ci.total} done)`
    : ci.state === "failed" || ci.state === "cancelled" ? `${ci.state}: ${ci.failed}`
    : ci.state === "waiting in line" ? "waiting for a runner or in the queue"
    : ci.state === "not started" && ci.deferred ? "tests not started, waiting for the merge queue"
    : ci.state === "not started" && ci.draft ? "not started: the pull request is a draft"
    : ci.state;
  // What happens next. A hold or a conflict is in the merge note beside this.
  const next = ci.state === "failed" || ci.state === "cancelled" || ci.deferred ? ""
    : ticket.merge_state === "waiting for CI" ? "merges by itself when CI passes"
    : ticket.merge_state === "ready" && ci.state === "passed" ? "waiting for your approval"
    : "";
  return <div className="ci-line" data-state={ci.state}>
    <p>{ci.url ? <a href={ci.url} target="_blank" rel="noreferrer">CI: {words}</a> : <>CI: {words}</>}
      {next && <> · {next}</>}
      {list && <span className="ci-asof"> · as of {relativeTime(ci.as_of, now)}</span>}</p>
    {list && ci.checks?.length > 0 && <details>
      <summary>Checks</summary>
      <ul>{ci.checks.map((check, index) => <li key={index}>{check.url ? <a href={check.url} target="_blank" rel="noreferrer">{check.name}</a> : check.name}: {check.state}</li>)}</ul>
    </details>}
  </div>;
}
