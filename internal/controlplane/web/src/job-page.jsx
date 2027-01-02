import React, { Fragment, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { ArrowLeft, ArrowUpRight, Ban, Check, ChevronRight, CircleAlert, CircleDashed, CirclePause, Copy, Download, LoaderCircle, Minus, Play, RotateCcw, ShieldAlert, ShieldCheck, Trash2, X, Zap } from "lucide-react";
import { copyText } from "@/lib/clipboard";
import { api, SignedOutError } from "./api.js";
import { AgentBadges } from "./agent-badge.jsx";
import { RetryAsNewJob } from "./retry-job.jsx";
import { harnessList, labelList, waitingForRunner } from "./agents.js";
import { State, relativeTime, useNow } from "./display.jsx";
import { failureReason, formatDuration, isFinished, jobState, linkParts, mergeGate, noPullRequest, prLink, prState, sourceLink, sourceLinkText, stateLabels } from "./jobs.js";
import { RiskBadge } from "./risk-badge.jsx";
import { MergePanel, readableConfidence, withoutConfidenceReport } from "./merge-confidence.jsx";
import { MarkdownText } from "./markdown.jsx";
import { Blocks, LogText, Result, RunFrame, RunText } from "./run-text.jsx";
import { jobHref } from "./routes.js";
import { ciAmount, formatUSD } from "./dashboard.js";
import { Source } from "./source-mark.jsx";
import { executionDuration, formatDelta, formatLogTimestamp, formatLogTimestampFull, gapTone, gateDecisionNote, groupExecutions, idleStatus, latestAction, noStepsNote, pipeline, pollEvents, runSpend, spend, stepGapMillis, stepTime, steps, stitchExecution } from "./step-log.js";
import { Button } from "@/components/ui/button";
import { CILine } from "./ci-line.jsx";
import { Decision } from "./decision.jsx";
import { asksOwner, holdSentences } from "./decision.js";
import { MergeAction } from "./merge-action.jsx";
import { reviewText, textConfidence, usePRText } from "./pr-confidence.js";
import { AddressedDisclosure, FindingList, latestReviewFindings, OpenFindingsPanel, partitionFindings, shouldShowOpenFindings } from "./review-findings.jsx";
import { ErrorBanner } from "@/components/ui/error-banner";

const pollMillis = 2000;
const eventPage = 128;

// PullRequest links the job's pull request and says whether it is open,
// merged or closed, and since when.
function PullRequest({ ticket, link }) {
  const state = prState(ticket);
  return <span className="job-pr-value">
    <a href={link} target="_blank" rel="noreferrer">#{ticket.pr_number}</a>
    {state && <> · {ticket.merged_in ? <a href={prLink({ ...ticket, pr_number: ticket.merged_in })} target="_blank" rel="noreferrer">Merged in #{ticket.merged_in}</a> : state}{ticket.pr_state_at && <> <time dateTime={ticket.pr_state_at}>{relativeTime(ticket.pr_state_at)}</time></>}</>}
  </span>;
}

// useRunsEvents reads events for every run in one logical execution, preserving
// already-loaded pre-gate logs when a continuation run starts and doing one
// final fetch when a live run finishes.
export function useRunsEvents(runs = [], onSignedOut) {
  const [byRun, setByRun] = useState({});
  const stateRef = useRef(new Map());
  const cursorsRef = useRef(new Map());
  const onSignedOutRef = useRef(onSignedOut);
  onSignedOutRef.current = onSignedOut;
  const runsKey = runs.map(run => `${run.id}:${pollEvents(run) ? 1 : 0}`).join("|");

  useEffect(() => {
    const active = new Map(runs.map(run => [run.id, pollEvents(run)]));
    for (const [id, entry] of stateRef.current.entries()) {
      if (!active.has(id) || entry.live !== active.get(id)) {
        entry.stop();
        stateRef.current.delete(id);
      }
      if (!active.has(id)) {
        cursorsRef.current.delete(id);
      }
    }

    for (const run of runs) {
      if (stateRef.current.has(run.id)) continue;
      const runID = run.id;
      const live = pollEvents(run);
      let stopped = false;
      let cursor = cursorsRef.current.get(runID) || 0;
      let timer;
      const controller = new AbortController();
      const entry = {
        live,
        stop: () => { stopped = true; window.clearTimeout(timer); controller.abort(); },
      };
      stateRef.current.set(runID, entry);

      async function poll() {
        let retry = false;
        try {
          let more = true;
          while (more && !stopped) {
            const page = await api(`/api/v1/runs/${encodeURIComponent(runID)}/events?after=${cursor}`, { signal: controller.signal });
            if (stopped) return;
            cursor = page.cursor;
            cursorsRef.current.set(runID, cursor);
            setByRun(previous => {
              const prior = previous[runID] || { events: [], error: "", loaded: false };
              return {
                ...previous,
                [runID]: { events: [...prior.events, ...page.events], error: "", loaded: true },
              };
            });
            more = page.events.length === eventPage;
          }
        } catch (failure) {
          if (stopped || failure?.name === "AbortError") return;
          if (failure instanceof SignedOutError) {
            onSignedOutRef.current?.();
            return;
          }
          retry = true;
          setByRun(previous => {
            const prior = previous[runID] || { events: [], error: "", loaded: false };
            return { ...previous, [runID]: { ...prior, error: failure.message } };
          });
        }
        if (!stopped && (retry || live)) timer = window.setTimeout(poll, pollMillis);
      }
      poll();
    }
  }, [runsKey]);

  useEffect(() => () => {
    for (const entry of stateRef.current.values()) entry.stop();
    stateRef.current.clear();
  }, []);

  const eventsByRun = {};
  let error = "";
  let loaded = runs.length > 0;
  for (const run of runs) {
    const snap = byRun[run.id];
    eventsByRun[run.id] = snap?.events || [];
    if (snap?.error) error = snap.error;
    if (!snap?.loaded) loaded = false;
  }
  return { eventsByRun, error, loaded };
}

const stepIcons = {
  succeeded: [Check, "text-success"],
  approved: [Check, "text-success"],
  held: [CircleAlert, "text-warning"],
  waiting_for_ci: [CirclePause, "text-info"],
  waiting: [CirclePause, "text-warning"],
  running: [LoaderCircle, "text-info state-working"],
  failed: [CircleAlert, "text-danger"],
  denied: [X, "text-danger"],
  timed_out: [CircleAlert, "text-danger"],
  cancelled: [Minus, "text-muted-foreground"],
  skipped: [Minus, "text-faint"],
  pending: [CircleDashed, "text-faint"],
  unknown: [Minus, "text-faint"],
};

const stateWords = { succeeded: "Passed", approved: "Approved", held: "Held", waiting_for_ci: "Awaiting CI", waiting: "Waiting", running: "Running", failed: "Failed", denied: "Denied", timed_out: "Timed out", cancelled: "Cancelled", skipped: "Skipped", pending: "Pending", unknown: "" };

function stepStatusText(step, now, fallbackToWord = false) {
  if (step.state === "approved") return "Approved";
  if (step.state === "denied") return "Denied";
  if (step.state === "held") return "Held";
  if (step.state === "waiting_for_ci") return "Awaiting CI";
  if (step.state === "waiting") return "Waiting";
  if (step.state === "pending") return "Pending";
  if (step.state === "skipped") return step.outcome === "resumed" ? "Resumed" : "Skipped";
  if (step.state === "timed_out") return stepTime(step, now) || "Timed out";
  if (step.state === "cancelled") return stepTime(step, now) || "Cancelled";
  const timed = stepTime(step, now);
  return timed || (fallbackToWord ? stateWords[step.state] || "" : "");
}

// Agent records identify the invoked harness and requested or harness-reported
// model, not an independently provider-confirmed model. A script can call other tools, so an empty agent
// record is not proof that no external model was used.
function StepExecutionDetails({ step, pipeline = false }) {
  const recorded = step.agentSource === "recorded" || (!step.agentSource && Array.isArray(step.agents));
  const hasAgents = Array.isArray(step.agents) && step.agents.length > 0;
  if (!step.executionRecorded && !hasAgents && !step.shell) return null;
  const shell = step.shell || (recorded && (step.kind === "step" || step.kind === "script"));
  // A running step that should have an agent may not have named it yet.
  const starting = step.state === "running" && step.plannedAgents > 0;
  const executor = hasAgents ? ""
    : step.kind === "gate" ? "Approval gate"
    : step.kind === "trigger" ? "Trigger"
    : shell && !starting ? "Script"
    : "";
  return <span className={pipeline ? "step-executor pipeline-executor" : "step-executor"}>
    {executor && <span className="step-executor-label">{executor}</span>}
    {hasAgents && <AgentBadges agents={step.agents} step={step.name} showHarness />}
    {step.executionRecorded && step.runner && <span className="step-executor-runner">Runner: {step.runner}</span>}
  </span>;
}

// Pipeline draws the pipeline's steps left to right, joined in the order they
// run. Each node shows how far the latest attempt got. Choosing one opens its
// output below.
function Pipeline({ nodes, onChoose, now = Date.now(), compact = false, ariaLabel = "Pipeline" }) {
  return <section className={compact ? "pipeline pipeline-compact" : "pipeline"} aria-label={ariaLabel}>
    <ol>{nodes.map((step, index) => {
      const [Icon, tone] = stepIcons[step.state] || stepIcons.unknown;
      const empty = !onChoose || (!step.output && !step.error);
      const meta = stepStatusText(step, now, true);
      return <li key={step.name} data-state={step.state}>
        {index > 0 && <span className="pipeline-edge" aria-hidden="true" />}
        <button type="button" className="pipeline-node" disabled={empty} onClick={onChoose ? () => onChoose(step.name) : undefined} aria-label={`${step.label || step.name}: ${stateWords[step.state] || step.state}`}>
          <Icon className={`size-4 shrink-0 ${tone}`} aria-hidden="true" />
          <span className="pipeline-name">{step.label || step.name}</span>
          <span className="pipeline-meta">{meta}</span>
          {!compact && <StepExecutionDetails step={step} pipeline />}
        </button>
      </li>;
    })}</ol>
  </section>;
}

// The output pane follows new lines while the reader is at its end.
function StepOutput({ text, agent, lineTimes, idle }) {
  const pane = useRef(null);
  const following = useRef(true);
  useLayoutEffect(() => {
    if (pane.current && following.current) pane.current.scrollTop = pane.current.scrollHeight;
  }, [text]);
  const scrolled = () => {
    const node = pane.current;
    following.current = node.scrollHeight - node.scrollTop - node.clientHeight < 24;
  };
  const footer = idle ? (
    <div className="step-output-foot" data-stalled={idle.stalled ? "true" : undefined}>
      <span className="step-output-idle-dot" aria-hidden="true" />
      <span className="step-output-idle-text">{idle.label}</span>
      {idle.since && <time className="step-output-idle-at" dateTime={idle.since} title={formatLogTimestampFull(idle.since)}>Last event {formatLogTimestamp(idle.since)}</time>}
    </div>
  ) : null;
  return <RunFrame text={text} className="run-log" footer={footer}>
    <div ref={pane} className="step-output" onScroll={scrolled} tabIndex={0}><LogText text={text} agent={agent} lineTimes={lineTimes} /></div>
  </RunFrame>;
}

// WorkspaceRestore tucks behind-the-scenes checkpoint restore (resumed checkout)
// output into a collapsed detail/note below the approved gate, only
// auto-expanding if the restore itself fails.
function WorkspaceRestore({ restore, now }) {
  const failed = restore.state === "failed" || restore.state === "timed_out";
  const running = restore.state === "running";
  const [open, setOpen] = useState(failed);
  useEffect(() => { if (failed) setOpen(true); }, [failed]);
  const hasOutput = Boolean(restore.output || restore.error);
  const duration = stepTime(restore, now);
  const label = failed
    ? `Workspace restore failed${restore.runner ? ` on ${restore.runner}` : ""}`
    : running
      ? `Restoring workspace${restore.runner ? ` on ${restore.runner}` : ""}`
      : `Workspace restored${restore.runner ? ` on ${restore.runner}` : ""}`;
  const [Icon, tone] = failed
    ? [CircleAlert, "text-danger"]
    : running
      ? [LoaderCircle, "text-info state-working"]
      : [Check, "text-muted-foreground"];

  if (!hasOutput) {
    return <div className="step-restore step-restore-note" data-state={restore.state}>
      <Icon className={`size-3.5 shrink-0 ${tone}`} aria-hidden="true" />
      <span className="step-restore-label">{label}</span>
      {duration && <span className="step-restore-time">{duration}</span>}
    </div>;
  }

  return <details className="step-restore" data-state={restore.state} open={open}>
    <summary className="step-restore-summary" onClick={event => { event.preventDefault(); setOpen(value => !value); }}>
      <ChevronRight className="step-restore-chevron size-3.5 shrink-0" aria-hidden="true" />
      <Icon className={`size-3.5 shrink-0 ${tone}`} aria-hidden="true" />
      <span className="step-restore-label">{label}</span>
      {restore.error && <span className="step-restore-error">{restore.error}</span>}
      {duration && <span className="step-restore-time">{duration}</span>}
    </summary>
    {open && <StepOutput text={restore.output || restore.error} lineTimes={restore.output ? restore.line_times : undefined} idle={running ? idleStatus(restore, now) : null} />}
  </details>;
}

function StepOutputSkeleton() {
  return <div className="step-output-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading step output</span>
    <span className="skeleton skeleton-code-line" style={{ width: "68%" }} aria-hidden="true" />
    <span className="skeleton skeleton-code-line" style={{ width: "84%" }} aria-hidden="true" />
    <span className="skeleton skeleton-code-line" style={{ width: "52%" }} aria-hidden="true" />
  </div>;
}

const stepSkeletonWidths = ["78px", "96px", "68px", "88px", "74px"];

function StepListSkeleton({ count = 3, standalone = true }) {
  const rows = Array.from({ length: count }, (_, index) => (
    <div key={index} className="skeleton-step-row" aria-hidden="true">
      <span className="skeleton skeleton-dot" />
      <span className="skeleton skeleton-title" style={{ width: stepSkeletonWidths[index % stepSkeletonWidths.length] }} />
      <span />
      <span className="skeleton skeleton-meta" style={{ width: "44px" }} />
      <span className="skeleton skeleton-dot" />
    </div>
  ));
  if (!standalone) return <div className="steps" aria-hidden="true">{rows}</div>;
  return <div className="steps steps-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading steps</span>
    {rows}
  </div>;
}

function JobDetailSkeleton() {
  return <div className="page-skeleton job-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading job</span>
    <div className="job-head" aria-hidden="true">
      <div className="job-head-title">
        <span className="skeleton skeleton-page-title" style={{ width: "320px", maxWidth: "70%" }} />
        <span className="skeleton skeleton-meta" style={{ width: "160px" }} />
      </div>
      <div className="job-actions">
        <span className="skeleton skeleton-pill" style={{ width: "78px" }} />
        <span className="skeleton skeleton-button-sm" style={{ width: "84px" }} />
      </div>
    </div>
    <dl className="job-facts" aria-hidden="true">
      {[["48px", "88px"], ["68px", "124px"], ["44px", "72px"], ["72px", "96px"], ["64px", "76px"], ["52px", "82px"]].map(([dtWidth, ddWidth], index) => (
        <div key={index}>
          <dt><span className="skeleton skeleton-meta" style={{ width: dtWidth }} /></dt>
          <dd><span className="skeleton skeleton-title" style={{ width: ddWidth }} /></dd>
        </div>
      ))}
    </dl>
    <div className="run" aria-hidden="true">
      <div className="run-head">
        <span className="skeleton skeleton-heading" style={{ width: "84px" }} />
        <span className="skeleton skeleton-meta" style={{ width: "128px" }} />
        <span className="skeleton skeleton-meta" style={{ width: "54px" }} />
      </div>
      <div className="pipeline">
        <div className="skeleton-pipeline-nodes">
          {[0, 1, 2, 3].map(stepIndex => <Fragment key={stepIndex}>
            {stepIndex > 0 && <span className="pipeline-edge" />}
            <div className="skeleton-pipeline-node">
              <span className="skeleton skeleton-title" style={{ width: stepIndex % 2 === 0 ? "68px" : "84px" }} />
              <span className="skeleton skeleton-meta" style={{ width: "52px" }} />
            </div>
          </Fragment>)}
        </div>
      </div>
      <StepListSkeleton count={4} standalone={false} />
    </div>
  </div>;
}

function Step({ step, previousStep, chosen, now, eventsLoaded = true }) {
  const [Icon, tone] = stepIcons[step.state] || stepIcons.unknown;
  const empty = !step.output && !step.error;
  const [open, setOpen] = useState(step.state === "failed" || step.state === "running");
  const item = useRef(null);
  useEffect(() => { if (step.state === "failed" || step.state === "running") setOpen(true); }, [step.state]);
  useEffect(() => {
    if (!chosen) return;
    setOpen(true);
    item.current?.scrollIntoView?.({ block: "nearest", behavior: "smooth" });
  }, [chosen]);
  const gateNote = gateDecisionNote(step);
  const loadingOutput = open && empty && !eventsLoaded && (step.state === "running" || step.state === "failed");
  const startedLabel = step.started_at ? formatLogTimestamp(step.started_at) : "";
  const startedFull = step.started_at ? formatLogTimestampFull(step.started_at) : "";
  const startedISO = startedLabel ? new Date(Date.parse(step.started_at)).toISOString() : "";
  const gapMs = stepGapMillis(step, previousStep);
  const gapLabel = gapMs !== null && gapMs >= 1000 ? formatDelta(gapMs) : "";
  const gapLevel = gapMs !== null ? gapTone(gapMs) : "";
  const idle = step.state === "running" ? idleStatus(step, now) : null;
  const timeTooltip = [startedFull ? `Started ${startedFull}` : "", gapLabel ? `${gapLabel} after previous step` : ""].filter(Boolean).join(" · ") || undefined;
  return <li ref={item} className="step" data-state={step.state}>
    <button type="button" className="step-row" aria-expanded={open} disabled={empty} onClick={() => setOpen(value => !value)}>
      <Icon className={`size-4 shrink-0 ${tone}`} aria-hidden="true" />
      <span className="step-title">
        <span className="step-title-line">
          <span className="step-name">{step.label || step.name}</span>
          {startedLabel && <span className="step-started" title={startedFull}>
            <time dateTime={startedISO}>{startedLabel}</time>
            {gapLabel && <span className="step-gap" data-gap={gapLevel || undefined}>{gapLabel}</span>}
          </span>}
          {idle && <span className="step-idle" data-stalled={idle.stalled ? "true" : undefined}>{idle.label}</span>}
        </span>
        <StepExecutionDetails step={step} />
      </span>
      {step.error
        ? <span className="step-error">{step.error}</span>
        : gateNote
          ? <span className="step-note" title={gateNote}>{gateNote}</span>
          : <span className="step-error" />}
      <span className="step-spend">{spend(step)}</span>
      <span className="step-time" title={timeTooltip}>{stepStatusText(step, now, false)}</span>
      <ChevronRight className="step-chevron size-4" aria-hidden="true" />
    </button>
    {open && !empty && <StepOutput text={step.output || step.error} agent={step.kind === "agent"} lineTimes={step.output ? step.line_times : undefined} idle={idle} />}
    {loadingOutput && <StepOutputSkeleton />}
    {step.restore && <WorkspaceRestore restore={step.restore} now={now} />}
  </li>;
}

// The runner's successful merge step is a handoff, not a confirmed GitHub
// merge. Reflect the latest shipping state without changing raw step names,
// logs, or the recorded execution result.
function markMergeHandoff(list, held, awaitingCI) {
  if (!held && !awaitingCI) return list;
  return list.map(step => step.name === "merge" && step.state === "succeeded"
    ? awaitingCI ? { ...step, label: "Merge handoff", state: "waiting_for_ci" } : { ...step, state: "held" }
    : step);
}

function Run({ runs, number, presetSteps, knownSteps = [], waitingFor, waitingForLabels = [], held = false, awaitingCI = false, ticket = null, entries = [], isLatest = false, nextExecutionStartedAt = "", rounds = [], onSignedOut }) {
  const { eventsByRun, error, loaded } = useRunsEvents(runs, onSignedOut);
  const stitched = stitchExecution(runs, eventsByRun, { ticket, entries, isLatest, nextExecutionStartedAt });
  // Each row takes its planned agents and shell script from the preset.
  const described = new Map(pipeline(knownSteps, stitched.list, stitched.status).map(step => [step.name, step]));
  const list = markMergeHandoff(stitched.list.map(step => {
    const { agents, agentSource, shell, plannedAgents } = described.get(step.name) || step;
    return { ...step, agents, agentSource, shell, plannedAgents };
  }), held, awaitingCI);
  const firstRun = runs[0];
  const lastRun = runs[runs.length - 1];
  const now = useNow(stitched.status === "running");
  const current = stitched.status === "running" ? list.find(step => step.state === "running") : null;
  const action = current ? latestAction(current.output) : "";
  const currentIdle = current ? idleStatus(current, now) : null;
  const restoreIdle = !current && stitched.activeRestore ? idleStatus(stitched.activeRestore, now) : null;
  const nodes = presetSteps ? markMergeHandoff(pipeline(presetSteps, stitched.list, stitched.status), held, awaitingCI) : [];
  const allStages = runs.flatMap(run => run.stages || []);
  const duration = executionDuration(runs, now);
  const attemptSpend = runSpend(allStages);
  const patchRun = [...runs].reverse().find(run => run.patch);
  const statusText = stitched.status === "queued"
    ? waitingForRunner(waitingFor, waitingForLabels)
    : stitched.status === "denied"
      ? "denied"
      : stitched.status === "timed_out"
        ? "timed out"
        : stitched.status === "cancelled"
          ? "cancelled"
          : `${stitched.status.replaceAll("_", " ")} on ${lastRun.runner || "a runner"}`;
  // chosen counts each choice, so choosing the same step twice still opens it.
  const [chosen, setChosen] = useState({ name: "", times: 0 });
  const choose = name => setChosen(previous => ({ name, times: previous.times + 1 }));
  const [open, setOpen] = useState(isLatest);
  const prevIsLatest = useRef(isLatest);
  useEffect(() => {
    if (prevIsLatest.current && !isLatest) setOpen(false);
    prevIsLatest.current = isLatest;
  }, [isLatest]);
  const bodyID = `run-body-${number}`;
  let previousTimedStep = null;
  return <section className={`run${open ? "" : " run-collapsed"}`} aria-label={`Attempt ${number}`}>
    <h2 className="run-heading">
      <button
        type="button"
        className="run-head run-head-toggle"
        aria-expanded={open}
        aria-controls={open ? bodyID : undefined}
        onClick={() => setOpen(value => !value)}
      >
        <ChevronRight className="run-chevron size-4 shrink-0" aria-hidden="true" />
        <span className="run-title">Attempt {number}</span>
        <span>{statusText}</span>
        {firstRun.resume_from_step && <span>resumed from {firstRun.resume_from_step}</span>}
        {duration && <span>{duration}</span>}
        {attemptSpend && <span>{attemptSpend}</span>}
      </button>
    </h2>
    {open && <div id={bodyID} className="run-attempt-body">
      {rounds.length > 0 && <section className="panel" aria-labelledby={`review-history-${number}`}>
        <h3 id={`review-history-${number}`} className="label">Review history · Attempt {number}</h3>
        <ReviewRounds rounds={rounds} />
      </section>}
      {patchRun && <p className="run-patch">
        <a href={`/api/v1/runs/${encodeURIComponent(patchRun.id)}/patch`} download><Download className="size-3.5" aria-hidden="true" />Download the change as a patch</a>
        <span>This attempt could not push its work. Apply it with <code>git am</code>.</span>
      </p>}
      {current
        ? <p className="run-now" data-stalled={currentIdle?.stalled ? "true" : undefined} aria-live="polite">
            <span className="run-now-step">{current.name}</span>
            <span className="run-now-action">{action || "Working"}</span>
            {currentIdle && <span className="run-now-idle" data-stalled={currentIdle.stalled ? "true" : undefined}>{currentIdle.label}</span>}
          </p>
        : stitched.activeRestore && <p className="run-now" data-stalled={restoreIdle?.stalled ? "true" : undefined} aria-live="polite">
            <span className="run-now-step">restore</span>
            <span className="run-now-action">Restoring workspace</span>
            {restoreIdle && <span className="run-now-idle" data-stalled={restoreIdle.stalled ? "true" : undefined}>{restoreIdle.label}</span>}
          </p>}
      {error && <ErrorBanner message={error} />}
      {nodes.length > 0 && <Pipeline nodes={nodes} onChoose={choose} now={now} />}
      {stitched.orphanRestores?.map(restore => <WorkspaceRestore key={restore.run_id} restore={restore} now={now} />)}
      {list.length > 0
        ? <ol className="steps">{list.map(step => {
            const prev = previousTimedStep;
            if (step.kind === "gate") previousTimedStep = null;
            else if (step.started_at && Number.isFinite(Date.parse(step.started_at))) previousTimedStep = step;
            return <Step key={step.name} step={step} previousStep={prev} chosen={chosen.name === step.name ? chosen.times : 0} now={now} eventsLoaded={loaded} />;
          })}</ol>
        : (!loaded && stitched.status !== "queued")
          ? (!error && <StepListSkeleton count={Math.max(2, Math.min(presetSteps?.length || 3, 5))} />)
          : <p className="page-note">{noStepsNote(stitched.status, loaded)}</p>}
    </div>}
  </section>;
}

// Linked shows text with its web links made into links.
function Linked({ text }) {
  return linkParts(text).map((part, index) => part.href
    ? <a key={index} href={part.href} target="_blank" rel="noreferrer">{part.href}</a>
    : <Fragment key={index}>{part.text}</Fragment>);
}

// Prompt is the job's prompt, rendered or as written.
function Prompt({ text }) {
  const [raw, setRaw] = useState(false);
  const [copied, setCopied] = useState("");
  async function copy() {
    try {
      await copyText(text);
      setCopied("Copied");
    } catch {
      setCopied("Could not copy");
    }
  }
  return <details className="panel prompt">
    <summary className="label">Prompt</summary>
    <div className="prompt-tools">
      <Button type="button" variant="ghost" size="sm" aria-pressed={raw} onClick={() => setRaw(value => !value)}>Raw</Button>
      <Button type="button" variant="ghost" size="sm" onClick={copy}><Copy className="size-3.5" aria-hidden="true" />{copied || "Copy"}</Button>
    </div>
    <div className="prompt-body" tabIndex={0}>
      {raw ? <pre className="prompt-raw">{text}</pre> : <MarkdownText text={text} className="prose" />}
    </div>
  </details>;
}

function History({ entries }) {
  const shown = entries.filter(entry => entry.kind !== "request" && entry.kind !== "cancellation");
  if (!shown.length) return null;
  return <section className="panel history" aria-labelledby="job-history">
    <h2 id="job-history" className="label">History</h2>
    <ol>{shown.map(entry => <li key={entry.id}>
      <div className="history-meta"><strong>{entry.author}</strong><time dateTime={entry.created_at}>{relativeTime(entry.created_at)}</time></div>
      <RunText text={entry.body || ""} />
    </li>)}</ol>
  </section>;
}

// resumableStep returns the failed step name when a failed job's latest run
// failed past checkout and persisted a workspace checkpoint.
export function resumableStep(state, latestRun, presetSteps = []) {
  if (state !== "failed" || !latestRun || !latestRun.checkpoint) return "";
  const stages = latestRun.stages || [];
  const step = latestRun.failed_step || stages.find(stage => stage.state === "failed" || stage.state === "timed_out")?.name || "";
  if (!step || step === "checkout") return "";
  const ordered = presetSteps.length
    ? presetSteps.map(entry => typeof entry === "string" ? entry : entry.name)
    : stages.map(stage => stage.name);
  if (ordered.length > 0) {
    const index = ordered.indexOf(step);
    const checkoutIndex = ordered.indexOf("checkout");
    if (index <= 0) return "";
    if (checkoutIndex >= 0 && index <= checkoutIndex) return "";
  }
  return step;
}

// RunAgain starts the pipeline again from its first step, or resumes from a
// failed step when a saved checkpoint is available.
function RunAgain({ ticketID, step = "", observedCheckpointRunID = "", cancelled = false, observedCancellationID = 0, onDone, onSignedOut }) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [open, setOpen] = useState(null);
  const [comment, setComment] = useState("");
  const [amendTests, setAmendTests] = useState(false);
  async function rerun(step = "") {
    setBusy(step ? "resume" : "full");
    setError("");
    try {
      const options = { method: "POST", body: { comment, ...(step ? { from_step: step, observed_checkpoint_run_id: observedCheckpointRunID, ...(amendTests ? { amend_tests: true } : {}) } : {}), ...(cancelled ? { observed_cancellation_id: observedCancellationID } : {}) } };
      await api(`/api/v1/tickets/${encodeURIComponent(ticketID)}/rerun`, options);
      await onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) {
        onSignedOut?.();
        return;
      }
      setError(failure.message);
    } finally {
      setBusy("");
    }
  }
  return <div className="run-again">
    <div className="run-again-buttons">
      {step && open === null && <Button variant="default" size="sm" onClick={() => setOpen(step)} disabled={Boolean(busy)} aria-busy={busy === "resume" || undefined}>
        {busy === "resume" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Play className="size-3.5" aria-hidden="true" />}
        {busy === "resume" ? "Starting" : `Retry from ${step}`}
      </Button>}
      {open === null && <Button type="button" variant="outline" size="sm" onClick={() => setOpen("")} disabled={Boolean(busy)} aria-busy={busy === "full" || undefined}>
        {busy === "full" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <RotateCcw className="size-3.5" aria-hidden="true" />}
        {busy === "full" ? "Starting" : "Run again"}
      </Button>}
    </div>
    {open !== null && <form className="run-again-form" onSubmit={event => { event.preventDefault(); rerun(open); }}>
      <label className="gate-instructions">
        <span>Instructions (optional)</span>
        <textarea className="field-control" rows={4} value={comment} onChange={event => setComment(event.target.value)} disabled={Boolean(busy)} />
      </label>
      {open === "implement" && <label className="text-xs">
        <input type="checkbox" checked={amendTests} onChange={event => setAmendTests(event.target.checked)} disabled={Boolean(busy)} /> An authored test is wrong: the instructions name it and state the expected result
      </label>}
      <div className="run-again-buttons">
        <Button type="submit" variant="default" size="sm" disabled={Boolean(busy)} aria-busy={Boolean(busy) || undefined}>
          {busy ? "Starting" : open ? `Retry from ${open}` : "Run again"}
        </Button>
        <Button type="button" variant="outline" size="sm" disabled={Boolean(busy)} onClick={() => { setOpen(null); setComment(""); setAmendTests(false); setError(""); }}>Dismiss</Button>
      </div>
    </form>}
    {error && <p className="form-error" role="alert">{error}</p>}
  </div>;
}

// CancelJob stops an active or needs_you job.
function CancelJob({ ticketID, onDone, onSignedOut }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function cancel() {
    setBusy(true);
    setError("");
    try {
      await api(`/api/v1/tickets/${encodeURIComponent(ticketID)}/cancel`, { method: "POST" });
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
  return <div className="cancel-job">
    <Button variant="outline" size="sm" className="text-danger" onClick={cancel} disabled={busy} aria-busy={busy || undefined}>
      {busy ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <Ban className="size-3.5" aria-hidden="true" />}
      {busy ? "Cancelling" : "Cancel"}
    </Button>
    {error && <p className="form-error" role="alert">{error}</p>}
  </div>;
}

// DeleteJob permanently removes an ended or needs_you job after inline
// confirmation, then returns to the jobs list.
function DeleteJob({ ticketID, onSignedOut }) {
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function remove() {
    setBusy(true);
    setError("");
    try {
      await api(`/api/v1/tickets/${encodeURIComponent(ticketID)}`, { method: "DELETE" });
      window.location.hash = "#/jobs";
    } catch (failure) {
      if (failure instanceof SignedOutError) {
        onSignedOut?.();
        return;
      }
      setError(failure.message);
      setConfirming(false);
    } finally {
      setBusy(false);
    }
  }
  return <div className="delete-job">
    {confirming
      ? <div className="delete-job-confirm">
        <span className="delete-job-note">Removes from Jobs; cost and metrics history are kept.</span>
        <Button type="button" variant="destructive" size="sm" onClick={remove} disabled={busy} aria-busy={busy || undefined}>
          {busy && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
          {busy ? "Deleting" : "Confirm delete"}
        </Button>
        <Button type="button" variant="outline" size="sm" onClick={() => setConfirming(false)} disabled={busy}>Cancel</Button>
      </div>
      : <Button type="button" variant="outline" size="sm" className="text-danger" onClick={() => { setError(""); setConfirming(true); }}><Trash2 className="size-3.5" aria-hidden="true" />Delete</Button>}
    {error && <p className="form-error" role="alert">{error}</p>}
  </div>;
}

// formatCountdown formats the remaining time until a gate timeout expires.
export function formatCountdown(value, now = Date.now()) {
  const time = Date.parse(value);
  if (!Number.isFinite(time)) return "";
  const remaining = time - now;
  if (remaining <= 0) return "Timed out";
  const seconds = Math.ceil(remaining / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ${minutes % 60}m`;
  const days = Math.floor(hours / 24);
  const remHours = hours % 24;
  return remHours ? `${days}d ${remHours}h` : `${days}d`;
}

// GatePanel shows a waiting job's approval gate, its details in a safe
// scrollable <pre> block, wait/timeout timing, and Approve/Deny controls.
function GatePanel({ ticket, canRun, rounds, onDone, onSignedOut }) {
  const gate = ticket.gate || {};
  const revision = gate.kind === "revision";
  const now = useNow(Boolean(gate.waiting_since || gate.timeout_at));
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [closed, setClosed] = useState(false);
  const [continueBlocked, setContinueBlocked] = useState(false);
  const locked = Boolean(busy || (revision && (closed || !gate.run_id)));

  async function decide(action) {
    if (locked || (action === "approve" && continueBlocked)) return;
    setBusy(action);
    setError("");
    try {
      const trimmed = reason.trim();
      const body = {
        ...(revision ? { run_id: gate.run_id } : {}),
        ...(trimmed ? { reason: trimmed } : {}),
      };
      await api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}/${action}`, {
        method: "POST", ...(Object.keys(body).length ? { body } : {}),
      });
      if (revision) setClosed(true);
      setReason("");
      await onDone?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) {
        onSignedOut?.();
        return;
      }
      if (revision && failure.status === 409) {
        setClosed(true);
        setError("This review action was not applied. Refresh the job to see the latest review.");
        const current = (await onDone?.())?.ticket;
        if (action === "approve" && current?.id === ticket.id && current.state === "waiting" &&
            current.gate?.kind === "revision" && current.gate.run_id === gate.run_id) {
          setContinueBlocked(true);
          setClosed(false);
          setError(`${failure.message} You can still stop this job.`);
        }
      } else {
        setError(failure.message);
      }
    } finally {
      setBusy("");
    }
  }

  const countdown = gate.timeout_at ? formatCountdown(gate.timeout_at, now) : "";
  return <section className="panel gate-panel" aria-labelledby="job-gate">
    <div className="gate-panel-head">
      <div className="gate-panel-title">
        <h2 id="job-gate" className="label"><CirclePause className="size-3.5" aria-hidden="true" />{revision ? "Review decision" : "Gate"}</h2>
        {gate.step && <code className="gate-panel-step">{gate.step}</code>}
      </div>
      {(gate.waiting_since || countdown) && <div className="gate-panel-timing">
        {gate.waiting_since && <span>Paused <time dateTime={gate.waiting_since}>{relativeTime(gate.waiting_since, now)}</time></span>}
        {countdown && <span className="gate-panel-timeout">{countdown === "Timed out" ? "Timed out" : <>Times out in <time dateTime={gate.timeout_at}>{countdown}</time></>}</span>}
      </div>}
    </div>
    {gate.message && <p className="prose gate-panel-message">{gate.message}</p>}
    {revision ? <>
      <ReviewRounds rounds={rounds} />
      <p className="prose">Click Continue to resume this job for up to two more revision and review rounds. Instructions are sent to the next revision. Stop ends the job without accepting the review.</p>
    </> : gate.details && <Blocks text={gate.details} className="gate-details" />}
    {canRun && <div className="gate-panel-controls">
      {revision ? <label className="gate-instructions">
        <span>Instructions (optional)</span>
        <textarea
          className="field-control"
          rows={4}
          value={reason}
          onChange={event => setReason(event.target.value)}
          disabled={locked}
        />
      </label> : <input
        type="text"
        className="field-control gate-reason-input"
        value={reason}
        onChange={event => setReason(event.target.value)}
        placeholder="Optional reason"
        aria-label="Reason"
        disabled={locked}
      />}
      <div className="gate-panel-buttons">
        <Button type="button" variant="default" size="sm" onClick={() => decide("approve")} disabled={locked || continueBlocked} aria-busy={busy === "approve" || undefined}>
          {busy === "approve" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : !revision && <Check className="size-3.5" aria-hidden="true" />}
          {revision ? (busy === "approve" ? "Continuing…" : "Continue for two more rounds") : (busy === "approve" ? "Approving" : "Approve")}
        </Button>
        <Button type="button" variant="destructive" size="sm" onClick={() => decide("deny")} disabled={locked} aria-busy={busy === "deny" || undefined}>
          {busy === "deny" ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" /> : <X className="size-3.5" aria-hidden="true" />}
          {revision ? (busy === "deny" ? "Stopping…" : "Stop") : (busy === "deny" ? "Denying" : "Deny")}
        </Button>
      </div>
    </div>}
    {error && <p className="form-error" role="alert">{error}</p>}
  </section>;
}

function gateRounds(gate) {
  if (gate?.kind !== "revision") return [];
  try {
    return JSON.parse(gate.details)?.rounds;
  } catch {
    return [];
  }
}

function reviewRounds(runs, gate) {
  const rounds = new Map();
  function add(batch) {
    if (!Array.isArray(batch)) return;
    for (const review of batch) {
      if (Number.isSafeInteger(review?.round) && review.round > 0) rounds.set(review.round, review);
    }
  }
  for (const { report } of runs) {
    add(gateRounds(report?.gate));
    add(report?.review_rounds);
  }
  add(gateRounds(gate));
  return [...rounds.values()].sort((a, b) => a.round - b.round);
}

const reviewVerdicts = {
  accepted: "Accepted",
  revision_needed: "Revision requested",
  human_decision_needed: "Needs a human decision",
};

function ReviewRounds({ rounds }) {
  if (!rounds.length) return null;
  return <div className="review-rounds">
    <p className="prose">Counts reflect what each review reported. A finding missing from a later review is not proof that it was resolved.</p>
    {rounds.map(review => {
      const { open, addressed } = partitionFindings(review.findings);
      const count = open.length + addressed.length;
      return <section key={review.round} className="review-round">
        <h3>Round {review.round} · {count} {count === 1 ? "finding" : "findings"}</h3>
        <p className="review-round-meta">
          {reviewVerdicts[review.verdict] || "Verdict unavailable"}
          {review.head && <> · Reviewed <code title={review.head}>{review.head.slice(0, 12)}</code></>}
        </p>
        {review.summary && <RunText text={review.summary} className="prose" />}
        <ReviewFindings findings={open} label={`Findings from round ${review.round}`} />
        <AddressedDisclosure findings={addressed} label={`Addressed findings from round ${review.round}`} />
      </section>;
    })}
  </div>;
}

function ReviewFindings({ findings, label }) {
  return <FindingList findings={findings} label={label} showStatus />;
}

function ReviewFeedback({ review }) {
  const needsDecision = review.verdict === "human_decision_needed";
  const data = latestReviewFindings({ review });
  return <OpenFindingsPanel
    data={data}
    id="review-title"
    className="review-feedback"
    title={needsDecision ? "Review needs your decision" : "Review requested changes"}
    emptyText={!data?.summary && !data?.open.length ? "The reviewer left no further details." : ""}
  />;
}

// carriedAssessment is an earlier attempt's assessment that still applies: every
// run since it resumed after the confidence step, keeping that step's verdict.
function carriedAssessment(runs, presetSteps) {
  const names = presetSteps.map(step => typeof step === "string" ? step : step.name);
  const at = runs.findLastIndex(run => run.confidence);
  const assessed = names.indexOf("confidence");
  const carried = at >= 0 && assessed >= 0 && runs.slice(at + 1).every(run => names.indexOf(run.resume_from_step) > assessed);
  return carried ? runs[at].confidence : null;
}

// MergeGatePanel shows the merge gate's decision, risk badge, and explanation
// when the ticket carries a persisted merge-gate verdict.
function MergeGatePanel({ ticket }) {
  const gate = mergeGate(ticket);
  if (!gate) return null;
  const approved = gate.decision?.value === "approve";
  const DecisionIcon = approved ? ShieldCheck : ShieldAlert;
  return <section className="panel merge-gate" data-decision={gate.decision?.value || undefined} data-risk={gate.risk?.level || undefined} aria-labelledby="job-merge-gate">
    <div className="merge-gate-head">
      <h2 id="job-merge-gate" className="label">Merge gate</h2>
      <div className="merge-gate-verdict">
        {gate.decision && <span className={`merge-gate-decision${approved ? " merge-gate-decision-approved" : " merge-gate-decision-review"}`}>
          <DecisionIcon className="size-3.5" aria-hidden="true" />
          <span>{gate.decision.label}</span>
        </span>}
        <RiskBadge ticket={ticket} />
      </div>
    </div>
    {gate.reason && <p className="prose merge-gate-reason"><Linked text={gate.reason} /></p>}
  </section>;
}

// ChainedPipelines renders direct downstream child jobs connected directly
// below the parent pipeline, showing each child's pipeline, live state, runner,
// inline step pipeline nodes, concise summary or gate prompt, and a link to
// open the full child job page.
function ChainedPipelines({ children = [], parentTitle = "" }) {
  if (!children.length) return null;
  return <section className="chained-pipelines" aria-labelledby="job-chained">
    <div className="chained-connector" aria-hidden="true" />
    <h2 id="job-chained" className="label chained-heading"><Zap className="size-3.5" aria-hidden="true" />Chained pipelines</h2>
    <ol className="chained-list">{children.map(child => {
      const childState = stateLabels[child.state] ? child.state : jobState(child);
      const childPipeline = child.pipeline || child.preset;
      const childSteps = Array.isArray(child.steps) ? child.steps : [];
      const originLabel = child.trigger_origin === "on_merge"
        ? "on merge"
        : child.trigger_origin
          ? <>from <code>{child.trigger_origin}</code></>
          : null;
      const waitingAtGate = childState === "waiting";
      const distinctTitle = child.title && child.title !== parentTitle ? child.title : "";
      return <li key={child.id} className="chained-card" data-state={childState}>
        <div className="chained-card-head">
          <div className="chained-card-meta">
            {childPipeline && <span className="preset-badge">{childPipeline}</span>}
            <State value={childState} />
            {originLabel && <span className="chained-origin">{originLabel}</span>}
            {child.runner && <span className="chained-runner">on {child.runner}</span>}
          </div>
          <a className="chained-job-link" href={jobHref(child.id)} title={child.title || child.id}>
            <span>Open job</span>
            <ArrowUpRight className="size-3.5" aria-hidden="true" />
          </a>
        </div>
        {distinctTitle && <p className="chained-title">{distinctTitle}</p>}
        {childSteps.length > 0 && <Pipeline nodes={childSteps} compact ariaLabel={`${childPipeline || child.id} pipeline`} />}
        {waitingAtGate && <div className="chained-gate">
          <CirclePause className="size-3.5 shrink-0 text-warning" aria-hidden="true" />
          <span className="chained-gate-text">
            {child.gate_step && <>Waiting at <code>{child.gate_step}</code>{child.gate_message ? " — " : ""}</>}
            {child.gate_message || (!child.gate_step ? "Waiting for approval" : "")}
          </span>
          <a className="chained-gate-link" href={jobHref(child.id)}>Review gate</a>
        </div>}
        {!waitingAtGate && child.summary && <Blocks text={child.summary} className={`chained-summary${childState === "failed" ? " chained-summary-failed" : ""}`} />}
      </li>;
    })}</ol>
  </section>;
}

// CopyJobID shows the raw job ID beside a compact button that copies it to the
// clipboard and confirms with brief "Copied" feedback.
function CopyJobID({ jobID }) {
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState("");
  const timerRef = useRef(null);

  useEffect(() => {
    window.clearTimeout(timerRef.current);
    setCopied(false);
    setCopyError("");
  }, [jobID]);

  useEffect(() => () => { window.clearTimeout(timerRef.current); }, []);

  async function handleCopy() {
    setCopyError("");
    try {
      await copyText(jobID);
      setCopied(true);
      window.clearTimeout(timerRef.current);
      timerRef.current = window.setTimeout(() => setCopied(false), 2000);
    } catch {
      setCopied(false);
      setCopyError("Could not copy job ID");
    }
  }

  return <div className="job-id-row">
    <code className="job-id-value">{jobID}</code>
    <button
      type="button"
      className={`job-id-copy${copied ? " job-id-copy-copied" : ""}`}
      onClick={handleCopy}
      aria-label={copied ? `Copied job ID ${jobID}` : `Copy job ID ${jobID}`}
      title={copied ? "Copied" : "Copy job ID"}
    >
      {copied ? <Check className="size-3" aria-hidden="true" /> : <Copy className="size-3" aria-hidden="true" />}
      <span>{copied ? "Copied" : "Copy"}</span>
    </button>
    <span className="sr-only" role="status" aria-live="polite">{copied ? "Copied job ID" : ""}</span>
    {copyError && <span className="job-id-copy-error" role="alert">{copyError}</span>}
  </div>;
}

export function JobView({ detail, role = "admin", error = "", onRetry, retrying = false, onChange, onSignedOut, prText }) {
  const canRun = role !== "viewer";
  const isAdmin = role === "admin";
  const { ticket, entries = [], runs = [], figures = null, ci_cost: ciCost = 0, steps: presetSteps = [], waiting_for: waitingFor = [], waiting_for_labels: waitingForLabels = [], runs_on: detailRunsOn = [], parent_id: detailParentID = "", retried_from: retriedFrom = null, retried_as: retriedAs = [], children = [] } = detail;
  const parentID = ticket.parent_ticket_id || detailParentID || "";
  const retriedFromID = ticket.retried_from_ticket_id || retriedFrom?.id || "";
  const runsOn = detailRunsOn.length ? detailRunsOn : (ticket.runs_on || []);
  const jobInputs = Object.entries(ticket.vars || {})
    .filter(([name, value]) => name !== "repo" && value !== "" && value != null)
    .sort(([a], [b]) => a.localeCompare(b));
  const state = jobState(ticket, runs.some(run => run.status === "running"));
  const finished = isFinished(state);
  const revisionGate = ticket.state === "waiting" && ticket.gate?.kind === "revision";
  const canCancel = !revisionGate && (!finished || state === "needs_you");
  const pr = prLink(ticket);
  const original = sourceLink(ticket);
  const prompt = entries.find(entry => entry.kind === "request")?.body || "";
  const result = [...runs].reverse().find(run => run.report?.summary)?.report.summary || "";
  const failure = state === "failed" ? failureReason(entries) : "";
  const grouped = groupExecutions(runs);
  // Only the latest attempt's: an earlier one assessed a different change.
  const confidence = grouped.at(-1)?.runs.findLast(run => run.confidence)?.confidence;
  const executions = grouped
    .map((group, idx) => ({
      ...group,
      nextExecutionStartedAt: grouped[idx + 1]?.runs[0]?.started_at || "",
      rounds: reviewRounds(group.runs, idx === grouped.length - 1 && revisionGate ? ticket.gate : null),
    }))
    .reverse();
  const latestRun = runs[runs.length - 1];
  const retryStep = resumableStep(state, latestRun, presetSteps);
  const elapsedMillis = typeof figures?.elapsed === "number" && figures.elapsed > 0 ? figures.elapsed / 1e6 : 0;
  const totalElapsed = elapsedMillis > 0 ? formatDuration(elapsedMillis) : "";
  // The tokens and reported cost are the server's totals; the rest adds up here.
  const stages = runs.flatMap(run => run.stages || []);
  const totalSpend = figures ? runSpend(ciCost > 0 ? [...stages, { estimated_cost: ciCost }] : stages, figures) : "";
  const agentSpend = (figures?.cost || 0) + stages.reduce((sum, stage) => sum + (stage.estimated_cost || 0), 0);
  // A step with no price leaves the agents' part unknown, not smaller.
  const agentsKnown = !stages.some(stage => stage.cost_unknown && (stage.estimated_cost == null || stage.no_list_price));
  const waitingWarning = waitingFor.length > 0 && waitingForLabels.length > 0
    ? `No online runner has ${harnessList(waitingFor)} and ${labelList(waitingForLabels)}, which this job requires, so it cannot start. Configure a runner with them and restart the runner.`
    : waitingFor.length > 0
      ? `No online runner has ${harnessList(waitingFor)}, which this job's agents run, so it cannot start. Install ${waitingFor.length === 1 ? "it" : "them"} on a runner and restart the runner.`
      : waitingForLabels.length > 0
        ? `No online runner has ${labelList(waitingForLabels)}, which this job targets, so it cannot start. Add ${waitingForLabels.length === 1 ? "it" : "them"} to a runner in runner.yaml and restart the runner.`
        : "";
  const earlier = confidence ? null : carriedAssessment(runs, presetSteps);
  const assessment = confidence || earlier;
  // A pull request that can merge, or whose job has finished, should have the
  // assessment its pipeline promises.
  const expected = !assessment && !!pr && (finished || ticket.can_merge) && presetSteps.some(step => (step.name || step) === "confidence");
  const unassessed = assessment ? !readableConfidence(assessment) : expected;
  // With nothing stored, the pull request's own table is shown.
  const readText = usePRText(ticket, !!pr);
  const text = prText ?? readText;
  const parsed = !assessment && text?.body ? textConfidence(text.body) : null;
  const review = text?.body ? reviewText(text.body) : "";
  const fromText = parsed && { ...parsed, at: text.updated_at };
  const openFindings = latestReviewFindings({
    rounds: executions[0]?.rounds || [],
    review: state === "failed" ? (detail.review || null) : null,
    prReview: review,
  });
  const showReviewFeedback = state === "failed" && Boolean(detail.review) && openFindings?.source === "review";
  const gateShowsRounds = revisionGate && openFindings?.source === "round";
  const showOpenFindings = shouldShowOpenFindings(openFindings)
    && !gateShowsRounds
    && !showReviewFeedback;
  // The card stands in for any copy of its table in what the agents wrote.
  const shown = readableConfidence(confidence) ? withoutConfidenceReport : text => text;
  const resultText = shown(result);
  const mergeAction = <MergeAction headed ticket={ticket} canRun={canRun} holdShown={(!unassessed && !!assessment?.hold) || (!!fromText && !!ticket.merge_state?.includes(`${fromText.percent}%`)) || !!fromText?.hold} unassessed={unassessed} fromText={!!fromText} reviewHref={pr} onDone={onChange} onSignedOut={onSignedOut} />;
  // A job that asks its owner has one block: the question, the assessment and
  // the buttons. A gate asks in its own block, so the panel only says why the
  // pull request is held.
  const gated = asksOwner(ticket) && ticket.state === "waiting";
  const asks = asksOwner(ticket) && !gated;
  const decision = asks && <Decision key={ticket.id} ticket={ticket} text={text ?? null} canRun={canRun} unassessed={unassessed} fromText={!!fromText} reviewHref={pr} onDone={onChange} onSignedOut={onSignedOut} />;
  const panel = !(gated && !confidence && !earlier && !expected) && <MergePanel decision={decision || undefined} waits={asksOwner(ticket)} confidence={confidence} earlier={earlier} expected={expected} fromText={fromText} reading={expected && text === null} review={review} mergeState={ticket.merge_state} ci={!asks && ticket.ci && ticket.pr_state === "open" ? <CILine ticket={ticket} list /> : null}>{asks ? null
    : gated ? holdSentences(ticket.merge_state).map(line => <p key={line} className="merge-note">{line}</p>)
    : mergeAction}</MergePanel>;
  return <div className="page job-page">
    <a className="back-link" href="#/jobs"><ArrowLeft className="size-3.5" aria-hidden="true" />Jobs</a>
    {error && <ErrorBanner message={error} onRetry={onRetry} retrying={retrying} />}
    {/* What the owner has to answer stands above everything else. */}
    {gated && <GatePanel key={`${ticket.id}:${ticket.gate?.step || ""}:${ticket.gate?.run_id || ""}`} ticket={ticket} canRun={canRun} rounds={executions[0]?.rounds || reviewRounds([], ticket.gate)} onDone={onChange} onSignedOut={onSignedOut} />}
    {asks && panel}
    {asks && showOpenFindings && <OpenFindingsPanel data={openFindings} />}
    <header className="job-head">
      <div className="job-head-title">
        <h1>{ticket.title || ticket.id}</h1>
        {ticket.id && <CopyJobID jobID={ticket.id} />}
      </div>
      <div className="job-actions">
        <State value={state} />
        {canRun && finished && <RunAgain key={`${ticket.id}:${latestRun?.id || ""}:${entries.findLast(entry => entry.kind === "cancellation")?.id || entries[entries.length - 1]?.id || 0}`} ticketID={ticket.id} step={retryStep} observedCheckpointRunID={latestRun?.id || ""} cancelled={ticket.state === "cancelled"} observedCancellationID={entries.findLast(entry => entry.kind === "cancellation")?.id || entries[entries.length - 1]?.id || 0} onDone={onChange} onSignedOut={onSignedOut} />}
        {state === "failed" && !retryStep && <p>No safe checkpoint available for retry.</p>}
        {canRun && state === "failed" && <RetryAsNewJob ticketID={ticket.id} reason={failure} />}
        {canRun && canCancel && <CancelJob ticketID={ticket.id} onDone={onChange} onSignedOut={onSignedOut} />}
        {isAdmin && finished && <DeleteJob ticketID={ticket.id} onSignedOut={onSignedOut} />}
      </div>
    </header>
    <dl className="job-facts">
      <div><dt>Source</dt><dd className="job-source"><Source source={ticket.source} />{original && <a href={original} target="_blank" rel="noreferrer">{sourceLinkText(original)}<ArrowUpRight className="size-3.5" aria-hidden="true" /></a>}</dd></div>
      {parentID && <div><dt>Parent job</dt><dd><a className="job-parent-link" href={jobHref(parentID)}>{parentID}</a></dd></div>}
      {retriedFromID && <div><dt>Retried from</dt><dd>{retriedFrom?.deleted
        ? <span className="job-retry-deleted">{retriedFromID} (deleted)</span>
        : <a className="job-retry-link" href={jobHref(retriedFromID)}>{retriedFromID}</a>}</dd></div>}
      {retriedAs.length > 0 && <div><dt>Retried as</dt><dd><span className="job-retry-list">{retriedAs.map((item, idx) => <Fragment key={item.id}>{idx > 0 && ", "}<a className="job-retry-link" href={jobHref(item.id)}>{item.id}</a></Fragment>)}</span></dd></div>}
      <div><dt>Repository</dt><dd>{ticket.repo}</dd></div>
      {ticket.base_branch && <div><dt>Base branch</dt><dd><code>{ticket.base_branch}</code></dd></div>}
      <div><dt>Pipeline</dt><dd>{ticket.pipeline || ticket.preset || ticket.agent}</dd></div>
      {runsOn.length > 0 && <div><dt>Runs on</dt><dd><span className="runner-labels">{runsOn.map(label => <span key={label} className="runner-label">{label}</span>)}</span></dd></div>}
      {jobInputs.length > 0 && <div><dt>Inputs</dt><dd><span className="job-inputs">{jobInputs.map(([name, value]) => <span key={name} className="job-input"><code>{name}</code><span>{value}</span></span>)}</span></dd></div>}
      <div><dt>Pull request</dt><dd>{pr ? <PullRequest ticket={ticket} link={pr} /> : noPullRequest(state)}</dd></div>
      {totalElapsed && <div><dt>Run time</dt><dd title="Combined run time across attempts, excluding wait time">{totalElapsed}</dd></div>}
      {ticket.merged_at && <div><dt>Start to merge</dt><dd>{formatDuration(Date.parse(ticket.merged_at) - Date.parse(ticket.created_at))}</dd></div>}
      {totalSpend && <div><dt>Spend</dt><dd>{ciCost > 0 ? <span>{totalSpend}<span className="spend-parts">{agentsKnown && `Agents ${formatUSD(agentSpend)} · `}CI {ciAmount(ciCost)}</span></span> : totalSpend}</dd></div>}
      <div><dt>Started by</dt><dd>{ticket.created_by}</dd></div>
      <div><dt>Created</dt><dd><time dateTime={ticket.created_at}>{relativeTime(ticket.created_at)}</time></dd></div>
    </dl>
    {/* The panel comes first, at full width. */}
    <div className="job-body">
      {!asks && panel}
      {!asks && showOpenFindings && <OpenFindingsPanel data={openFindings} />}
      <div className="job-main">
      {waitingWarning && <p className="page-warning" role="status">{waitingWarning}</p>}
      {showReviewFeedback && <ReviewFeedback review={detail.review} />}
      {failure && <section className="panel job-failure" aria-labelledby="job-failure">
        <h2 id="job-failure" className="label"><CircleAlert className="size-3.5" aria-hidden="true" />Why it failed</h2>
        <Blocks text={failure} className="prose" />
      </section>}
      <MergeGatePanel ticket={ticket} />
      {state === "waiting_for_ci" && <p className="page-note" role="status">Merge handoff complete. Awaiting CI and GitHub merge confirmation.</p>}
      {resultText && !failure && isFinished(state) && <section className="panel" aria-labelledby="job-result"><h2 id="job-result" className="label">Result</h2><Result text={resultText} /></section>}
      {prompt && <Prompt text={prompt} />}
      {executions.length ? executions.map(({ runs: execRuns, number, nextExecutionStartedAt, rounds }, index) => (
        <Fragment key={execRuns[0].id}>
          <Run
            runs={execRuns}
            number={number}
            presetSteps={index === 0 ? presetSteps : null}
            knownSteps={presetSteps}
            waitingFor={index === 0 ? waitingFor : []}
            waitingForLabels={index === 0 ? waitingForLabels : []}
            held={index === 0 && state === "needs_you"}
            awaitingCI={index === 0 && state === "waiting_for_ci"}
            ticket={ticket}
            entries={entries}
            isLatest={index === 0}
            nextExecutionStartedAt={nextExecutionStartedAt}
            rounds={revisionGate && index === 0 ? [] : rounds}
            onSignedOut={onSignedOut}
          />
          {index === 0 && <ChainedPipelines children={children} parentTitle={ticket.title} />}
        </Fragment>
      )) : <>
        {presetSteps.length > 0 && <Pipeline nodes={pipeline(presetSteps, [], "")} onChoose={() => {}} />}
        <p className="page-note">Waiting for a runner.</p>
        <ChainedPipelines children={children} parentTitle={ticket.title} />
      </>}
      <History entries={entries.map(entry => entry.kind === "request" || !entry.body ? entry : { ...entry, body: shown(entry.body) })} />
      </div>
    </div>
  </div>;
}

// pollJob says whether a job can still change on its own, so JobPage should
// keep polling its detail. A job in done, failed or cancelled with no active
// run and no open or shipping pull request has reached a terminal state.
export function pollJob(detail) {
  if (!detail?.ticket) return true;
  const { ticket, runs = [], children = [] } = detail;
  if (!["done", "failed", "cancelled"].includes(ticket.state)) return true;
  if (runs.some(run => pollEvents(run))) return true;
  if (ticket.pr_state === "open" || Boolean(ticket.shipping)) return true;
  if (children.some(child => !isFinished(stateLabels[child.state] ? child.state : jobState(child)))) return true;
  return false;
}

// The app keys this by job, so a reply for a job someone has left never shows under another.
export function JobPage({ jobID, role = "admin", onSignedOut }) {
  const [detail, setDetail] = useState(null);
  const [error, setError] = useState("");
  const [retrying, setRetrying] = useState(false);
  const loop = useRef(null);

  useEffect(() => {
    let stopped = false;
    let timer;
    let requestID = 0;
    let controller;

    const load = async () => {
      window.clearTimeout(timer);
      timer = undefined;
      controller?.abort();
      const currentController = new AbortController();
      controller = currentController;
      const currentID = ++requestID;
      let keepPolling = false;
      let next;
      try {
        next = await api(`/api/v1/tickets/${encodeURIComponent(jobID)}`, { signal: currentController.signal });
        if (stopped || currentID !== requestID) return;
        setDetail(next);
        setError("");
        keepPolling = pollJob(next);
      } catch (failure) {
        if (stopped || currentID !== requestID || failure?.name === "AbortError") return;
        if (failure instanceof SignedOutError) {
          onSignedOut?.();
          return;
        }
        setError(failure.message);
        keepPolling = true;
      }
      if (!stopped && currentID === requestID && keepPolling) {
        timer = window.setTimeout(load, pollMillis);
      }
      return next;
    };

    loop.current = load;
    load();
    return () => {
      stopped = true;
      loop.current = null;
      window.clearTimeout(timer);
      controller?.abort();
    };
  }, [jobID, onSignedOut]);

  const refresh = useCallback(() => loop.current?.(), []);
  const retry = useCallback(async () => {
    if (!loop.current) return;
    setRetrying(true);
    try {
      await loop.current();
    } finally {
      setRetrying(false);
    }
  }, []);
  if (!detail) return <div className="page job-page">
    <a className="back-link" href="#/jobs"><ArrowLeft className="size-3.5" aria-hidden="true" />Jobs</a>
    {error ? <ErrorBanner message={error} onRetry={retry} retrying={retrying} /> : <JobDetailSkeleton />}
  </div>;
  return <JobView detail={detail} role={role} error={error} onRetry={retry} retrying={retrying} onChange={refresh} onSignedOut={onSignedOut} />;
}
