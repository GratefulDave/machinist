import React, { useEffect, useState } from "react";
import { CILine } from "./ci-line.jsx";
import { LoaderCircle, Send } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";
import { MarkdownText } from "./markdown.jsx";
import { MergeAction } from "./merge-action.jsx";
import { branchName, cardQuestion, holdSentences, ownerQuestion, screenshots, section } from "./decision.js";
import { jobHref } from "./routes.js";
import { settingsCacheGeneration } from "./settings.js";
import "./decision.css";

// A pull request's text is read once per job update and shared by the board and
// the job page.
const texts = new Map();
let textsGeneration = -1;

// usePRText is the text of the job's pull request: null while it is read, then
// { body } or { failed }.
export function usePRText(ticket, enabled) {
  const [found, setFound] = useState({ key: "", text: null });
  const key = enabled && ticket?.pr_number ? `${ticket.id}:${ticket.updated_at}` : "";
  useEffect(() => {
    if (!key) return undefined;
    if (settingsCacheGeneration() !== textsGeneration) {
      texts.clear();
      textsGeneration = settingsCacheGeneration();
    }
    let current = true;
    if (!texts.has(key)) {
      texts.set(key, api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}/pr-text`)
        .then(answer => ({ body: answer?.body || "" }))
        .catch(() => { texts.delete(key); return { failed: true }; }));
    }
    texts.get(key).then(text => { if (current) setFound({ key, text }); });
    return () => { current = false; };
  }, [key, ticket?.id]);
  return found.key === key ? found.text : null;
}

// CardQuestion is the one line a board card asks.
export function CardQuestion({ ticket }) {
  const text = usePRText(ticket, ticket.state === "pr_ready");
  const question = cardQuestion(ticket, text?.body);
  return <a className="card-question" href={jobHref(ticket.id)} title={question}>{question}</a>;
}

// SendBack runs the job again on the same pull request with the person's words.
function SendBack({ ticket, asked, words, setWords, labelled, onDone, onSignedOut }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function send(event) {
    event.preventDefault();
    const answer = words.trim();
    if (!answer) return;
    setBusy(true);
    setError("");
    try {
      const comment = asked ? `The question was: ${asked}\nMy answer: ${answer}` : answer;
      await api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}/rerun`, { method: "POST", body: { comment } });
      setWords("");
      await onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) {
        onSignedOut?.();
        return;
      }
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }
  return <form className="decision-send" onSubmit={send}>
    <label htmlFor="decision-words">{asked ? "Your answer" : "Or say what to change"}</label>
    <textarea id="decision-words" rows={3} value={words} onChange={event => setWords(event.target.value)} />
    <Button type="submit" size="sm" variant={asked ? "default" : "outline"} disabled={busy || !words.trim()} aria-busy={busy || undefined}>
      {busy ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Send className="size-3.5" aria-hidden="true" />}
      {asked ? "Send answer" : "Send back"}
    </Button>
    <p className="decision-effect">Runs the job again on pull request #{ticket.pr_number} with your text. Nothing merges now.{labelled ? " The hold label stays." : ""}</p>
    {error && <p className="form-error" role="alert">{error}</p>}
  </form>;
}

// Decision is the first block of a job that waits for its owner: the question,
// what changes, what was not checked and what each button does.
export function Decision({ ticket, text, canRun, unassessed, reviewHref, onDone, onSignedOut }) {
  const body = text?.body || "";
  const open = ownerQuestion(body);
  const [words, setWords] = useState("");
  const asked = open && [open.context, open.question].filter(Boolean).join(" ");
  const answer = option => {
    setWords(`(${option.key}) ${option.text}`);
    document.getElementById("decision-words")?.focus();
  };
  const reply = { ticket, words, setWords, onDone, onSignedOut, labelled: /has the label/.test(ticket.merge_state || "") };
  const branch = branchName(ticket);
  const why = holdSentences(ticket.merge_state);
  const [first, ...more] = (section(body, "Summary") || body.trim()).split(/\n\s*\n/);
  const unchecked = section(body, "Not checked");
  const images = screenshots(body);
  return <section className="decision" aria-labelledby="decision-title">
    <p className="decision-kicker">Your decision</p>
    <h2 id="decision-title">{asked || (ticket.pr_number ? `Merge into ${branch}?` : "Look at the result of this job.")}</h2>
    {ticket.pr_number > 0 && <p className="decision-quiet">{ticket.title || ticket.id} · pull request #{ticket.pr_number} into {branch}</p>}
    {open?.options.length > 0 && <ul className="decision-options">{open.options.map(option => <li key={option.key}>{canRun
      ? <button type="button" aria-pressed={words === `(${option.key}) ${option.text}`} onClick={() => answer(option)}><b>{option.key}</b>{option.text}</button>
      : <><b>{option.key}</b>{option.text}</>}</li>)}</ul>}
    <CILine ticket={ticket} />
    {why.length > 0 && <div className="decision-why"><h3>Why it waits for you</h3><ul>{why.map(line => <li key={line}>{line}</li>)}</ul></div>}
    {ticket.pr_number > 0 && <>
      <h3>What changes</h3>
      {text === null && <p className="decision-quiet">Reading the pull request.</p>}
      {text?.failed && <p className="decision-quiet">The pull request text could not be read. Open the pull request to read it.</p>}
      {text && !text.failed && (first ? <MarkdownText text={first} /> : <p className="decision-quiet">The pull request has no summary.</p>)}
      {more.length > 0 && <details><summary>Full summary</summary><MarkdownText text={more.join("\n\n")} /></details>}
      {images.length > 0 && <div className="decision-shots">{images.map(url => <a key={url} href={url} target="_blank" rel="noopener noreferrer"><img src={url} alt="Screenshot from the pull request" loading="lazy" referrerPolicy="no-referrer" /></a>)}</div>}
      {text && !text.failed && <>
        <h3>Not checked</h3>
        {unchecked ? <MarkdownText text={unchecked} /> : <p className="decision-quiet">The pull request does not say what was not checked.</p>}
      </>}
    </>}
    {canRun && <div className="decision-actions">
      {open && <SendBack {...reply} asked={asked} />}
      <div className="decision-merge">
        <MergeAction bare into={branch} ticket={ticket} canRun={canRun} unassessed={unassessed} reviewHref={reviewHref} onDone={onDone} onSignedOut={onSignedOut} />
        {ticket.can_merge && <p className="decision-effect">{open ? "Merging now leaves the question open. " : ""}{reply.labelled ? "Approving removes the hold label. " : ""}Merges pull request #{ticket.pr_number} into {branch} once its checks pass.</p>}
      </div>
      {!open && ticket.pr_number > 0 && <SendBack {...reply} />}
    </div>}
  </section>;
}

// PRDecision reads the pull request's text for the block.
export function PRDecision(props) {
  const text = usePRText(props.ticket, true);
  return <Decision {...props} text={text} />;
}
