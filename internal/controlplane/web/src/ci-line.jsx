import { relativeTime, useNow } from "./display.jsx";

// CILine says where the checks of a job's open pull request stand. With
// `list`, it also lists each check.
export function CILine({ ticket, list }) {
  const ci = ticket.ci;
  const now = useNow(list && !!ci);
  if (!ci || ticket.pr_state !== "open") return null;
  const words = ci.state === "running" ? `running, ${ci.passed} of ${ci.total} passed` : ci.state === "failed" ? `failed: ${ci.failed}` : ci.state;
  return <div className="ci-line" data-state={ci.state}>
    <p>{ci.url ? <a href={ci.url} target="_blank" rel="noreferrer">CI: {words}</a> : <>CI: {words}</>}
      {list && <span className="ci-asof"> · as of {relativeTime(ci.as_of, now)}</span>}</p>
    {list && ci.checks?.length > 0 && <details>
      <summary>Checks</summary>
      <ul>{ci.checks.map((check, index) => <li key={index}>{check.url ? <a href={check.url} target="_blank" rel="noreferrer">{check.name}</a> : check.name}: {check.state}</li>)}</ul>
    </details>}
  </div>;
}
