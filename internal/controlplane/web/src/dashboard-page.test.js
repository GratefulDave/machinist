import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

function makeStats(overrides = {}) {
  const daily = [
    { day: "2026-11-27", jobs: 2, succeeded: 2, failed: 0, cancelled: 0, opened: 1, merged: 1, cost: 1.2, has_cost: true, tokens: 12_000, cost_unknown: 0, touches: 1, steps: { implement: 2, review: 1 } },
    { day: "2026-11-28", jobs: 3, succeeded: 2, failed: 1, cancelled: 0, opened: 2, merged: 1, cost: 2.0, has_cost: true, tokens: 18_000, cost_unknown: 0, touches: 0, steps: { implement: 3, review: 2 } },
    { day: "2026-11-29", jobs: 4, succeeded: 3, failed: 0, cancelled: 1, opened: 2, merged: 2, cost: 2.8, has_cost: true, tokens: 24_000, cost_unknown: 0, touches: 1, steps: { implement: 4, review: 2 } },
  ];
  return {
    days: 14,
    repositories: ["owner/app"],
    jobs: { total: 9, active: 1, waiting: 1, done: 6, failed: 1, cancelled: 0 },
    runs: { total: 9, succeeded: 7, failed: 1, cancelled: 1 },
    success_rate: 7 / 8,
    run_millis: { median: 75_000, p90: 190_000 },
    wait_millis: { median: 2_500, p90: 8_000 },
    tokens: 54_000,
    cost: 6.0,
    has_cost: true,
    cost_unknown: 0,
    cost_per_merged_pr: 1.5,
    daily,
    presets: [{ name: "coding", jobs: { total: 9, active: 1, done: 6, failed: 1, cancelled: 0 }, run_millis: 75_000 }],
    repos: [{ name: "owner/app", jobs: { total: 9, active: 1, done: 6, failed: 1, cancelled: 0 }, run_millis: 75_000 }],
    sources: [{ name: "linear", jobs: { total: 9, active: 1, done: 6, failed: 1, cancelled: 0 }, run_millis: 75_000 }],
    models: [],
    model_steps: [],
    prs: { opened: 5, merged: 4, merge_rate: 0.8 },
    merge_gate: { evaluated: 6, approved: 4, auto_merged: 3, held_policy: 1, held_tripwire: 1, low_risk: 4, medium_risk: 1, high_risk: 1 },
    cycle: {
      merged: 4,
      reviewed: 1,
      to_merge: { median: 1_800_000, p90: 5_400_000 },
      to_pr: { median: 420_000, p90: 900_000 },
      to_review: { median: 600_000, p90: 1_200_000 },
      review_to_merge: { median: 780_000, p90: 1_500_000 },
    },
    touches: { replies: 1, reruns: 0, reviews: 1, per_pr: 0.5 },
    steward: { retries: 2, rescued: 2 },
    steps: ["implement", "review"],
    ...overrides,
  };
}

async function mountDashboard(context, stats) {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/dashboard" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "Event", "MouseEvent", "HTMLElement", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.fetch = async () => ({ ok: true, status: 200, json: async () => stats });
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  const { DashboardPage } = await server.ssrLoadModule("/src/dashboard-page.jsx");
  await act(async () => root.render(React.createElement(DashboardPage, { onSignedOut: () => {} })));
  for (let i = 0; i < 60 && !document.querySelector("#panel-overview"); i++) {
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
  return dom;
}

test("Dashboard Overview leads with 4 KPI tiles, then charts, then breakdown tables, then collapsible detailed metrics", { timeout: 30000 }, async context => {
  await mountDashboard(context, makeStats());

  const panel = document.querySelector("#panel-overview");
  assert.ok(panel, "expected Overview tabpanel");
  const sections = [...panel.children];
  assert.equal(sections.length, 6, "Overview has KPI row, 2 chart rows, 2 breakdown rows, and 1 collapsible details section");

  // 1. Single top row of 4 KPI tiles.
  assert.ok(sections[0].classList.contains("stat-tiles"));
  assert.ok(sections[0].classList.contains("stat-tiles-4"));
  const topTiles = [...sections[0].querySelectorAll(".stat-tile")];
  assert.deepEqual(
    topTiles.map(tile => tile.querySelector(".label").textContent),
    ["PRs merged", "Cycle time", "Hands-free merges", "Jobs"],
  );
  assert.match(topTiles[0].textContent, /PRs merged.*4.*2 today · 4 last 7d/);
  assert.ok(topTiles[0].querySelector("svg.sparkline"));
  assert.match(topTiles[1].textContent, /Cycle time.*30m 0s.*90% under 1h 30m/);
  assert.match(topTiles[2].textContent, /Hands-free merges.*75%.*3 of 4 merged PRs · 2 PR Steward saves/);
  assert.match(topTiles[3].textContent, /Jobs.*9.*1 active · 1 waiting · 88% run success/);
  assert.ok(topTiles[3].querySelector("svg.sparkline"));

  // 2. Primary chart row immediately underneath KPI row: Pull requests per day + Runs per day.
  assert.ok(sections[1].classList.contains("chart-row"));
  assert.deepEqual(
    [...sections[1].querySelectorAll(".chart-title")].map(el => el.textContent),
    ["Pull requests per day", "Runs per day"],
  );

  // 3. Secondary chart row: Jobs started per day + Step runs per day.
  assert.ok(sections[2].classList.contains("chart-row"));
  assert.deepEqual(
    [...sections[2].querySelectorAll(".chart-title")].map(el => el.textContent),
    ["Jobs started per day", "Step runs per day"],
  );

  // 4. Breakdown tables below charts: By pipeline + By repository, then By source.
  assert.ok(sections[3].classList.contains("chart-row"));
  assert.deepEqual(
    [...sections[3].querySelectorAll(".chart-title")].map(el => el.textContent),
    ["By pipeline", "By repository"],
  );
  assert.equal(sections[4].querySelector(".chart-title")?.textContent, "By source");

  // 5. Granular secondary telemetry folded into one collapsible <details> section.
  const details = sections[5];
  assert.equal(details.tagName.toLowerCase(), "details");
  assert.ok(details.classList.contains("dashboard-details"));
  assert.equal(details.open, false, "detailed metrics starts collapsed");
  assert.match(details.querySelector("summary").textContent, /Detailed metrics.*Merge gate, time-to-merge stages, execution latency, and daily numbers/);
  assert.deepEqual(
    [...details.querySelectorAll(".dashboard-details-body > section")].map(sec => sec.getAttribute("aria-labelledby")),
    ["merge-gate-heading", "merge-heading", "execution-heading", "daily-heading"],
  );
  assert.equal(details.querySelectorAll("details").length, 0, "daily numbers sits directly inside detailed metrics without nested details");
  assert.equal(details.querySelectorAll('[aria-labelledby="daily-heading"] tbody tr').length, 3);
});

test("Dashboard Overview omits merge gate from detailed metrics summary and body when none evaluated", { timeout: 30000 }, async context => {
  await mountDashboard(context, makeStats({
    merge_gate: { evaluated: 0, approved: 0, auto_merged: 0, held_policy: 0, held_tripwire: 0, low_risk: 0, medium_risk: 0, high_risk: 0 },
  }));

  const details = document.querySelector("#panel-overview > details.dashboard-details");
  assert.ok(details);
  assert.doesNotMatch(details.querySelector("summary").textContent, /Merge gate/);
  assert.deepEqual(
    [...details.querySelectorAll(".dashboard-details-body > section")].map(sec => sec.getAttribute("aria-labelledby")),
    ["merge-heading", "execution-heading", "daily-heading"],
  );
});

test("Dashboard lists merged jobs with what they come to", { timeout: 30000 }, async context => {
  await mountDashboard(context, makeStats({ merged_jobs: [
    { id: "t_1", title: "First", repo: "owner/app", merged_in: 50, merged_at: "2026-11-29T10:00:00Z", millis: 3_600_000, cost: 2, estimated_cost: 0, priced: true },
    { id: "t_2", title: "Second", repo: "owner/app", pr_number: 7, merged_at: "2026-11-28T10:00:00Z", millis: 7_200_000, cost: 0, estimated_cost: 0, priced: false, deleted: true },
  ] }));
  const section = document.querySelector("#merged-jobs-heading").parentElement;
  assert.match(section.textContent, /2 jobs merged in the last 14 days/);
  assert.match(section.textContent, /\$2\.00/);
  assert.match(section.textContent, /1 job with no known price left out/);
  assert.match(section.textContent, /Merged in #50.*Price not known/);
  const rows = section.querySelectorAll("table.merged-jobs tbody tr");
  assert.ok(rows[0].querySelector('a[href="#/jobs/t_1"]'), "live merged job links to its detail page");
  assert.equal(rows[1].querySelector("a"), null, "deleted merged job must not render a broken link");
  assert.match(rows[1].textContent, /Second \(deleted\)/);
});

test("Dashboard renders job cost metrics, sparse over-time chart, by-pipeline cost comparison, and pipeline/step timing", { timeout: 30000 }, async context => {
  const codingDaily = [
    { day: "2026-11-27", finished_jobs: 1, success_jobs: 1, failed_jobs: 0, cancelled_jobs: 0, priced_jobs: 1, priced_success_jobs: 1, priced_failed_jobs: 0, unknown_jobs: 0, unknown_success_jobs: 0, unknown_failed_jobs: 0, total_spend: 2.0, success_spend: 2.0, failed_spend: 0, cancelled_spend: 0, total_spend_per_success: 2.0, avg_cost_per_job: 2.0, avg_cost_per_success: 2.0, avg_cost_per_failed: null },
    { day: "2026-11-28", finished_jobs: 0, success_jobs: 0, failed_jobs: 0, cancelled_jobs: 0, priced_jobs: 0, priced_success_jobs: 0, priced_failed_jobs: 0, unknown_jobs: 0, unknown_success_jobs: 0, unknown_failed_jobs: 0, total_spend: 0, success_spend: 0, failed_spend: 0, cancelled_spend: 0, total_spend_per_success: null, avg_cost_per_job: null, avg_cost_per_success: null, avg_cost_per_failed: null },
    { day: "2026-11-29", finished_jobs: 3, success_jobs: 1, failed_jobs: 2, cancelled_jobs: 1, priced_jobs: 2, priced_success_jobs: 1, priced_failed_jobs: 1, unknown_jobs: 1, unknown_success_jobs: 0, unknown_failed_jobs: 1, total_spend: 4.0, success_spend: 1.0, failed_spend: 3.0, cancelled_spend: 5.0, total_spend_per_success: 4.0, avg_cost_per_job: 2.0, avg_cost_per_success: 1.0, avg_cost_per_failed: 3.0 },
  ];
  const fastDaily = [
    { day: "2026-11-27", finished_jobs: 0, success_jobs: 0, failed_jobs: 0, cancelled_jobs: 0, priced_jobs: 0, priced_success_jobs: 0, priced_failed_jobs: 0, unknown_jobs: 0, unknown_success_jobs: 0, unknown_failed_jobs: 0, total_spend: 0, success_spend: 0, failed_spend: 0, cancelled_spend: 0, total_spend_per_success: null, avg_cost_per_job: null, avg_cost_per_success: null, avg_cost_per_failed: null },
    { day: "2026-11-28", finished_jobs: 1, success_jobs: 1, failed_jobs: 0, cancelled_jobs: 0, priced_jobs: 1, priced_success_jobs: 1, priced_failed_jobs: 0, unknown_jobs: 0, unknown_success_jobs: 0, unknown_failed_jobs: 0, total_spend: 1.0, success_spend: 1.0, failed_spend: 0, cancelled_spend: 0, total_spend_per_success: 1.0, avg_cost_per_job: 1.0, avg_cost_per_success: 1.0, avg_cost_per_failed: null },
    { day: "2026-11-29", finished_jobs: 0, success_jobs: 0, failed_jobs: 0, cancelled_jobs: 0, priced_jobs: 0, priced_success_jobs: 0, priced_failed_jobs: 0, unknown_jobs: 0, unknown_success_jobs: 0, unknown_failed_jobs: 0, total_spend: 0, success_spend: 0, failed_spend: 0, cancelled_spend: 0, total_spend_per_success: null, avg_cost_per_job: null, avg_cost_per_success: null, avg_cost_per_failed: null },
  ];
  const combinedDaily = [
    codingDaily[0],
    fastDaily[1],
    codingDaily[2],
  ];

  const stats = makeStats({
    job_cost: {
      finished_jobs: 5, success_jobs: 3, failed_jobs: 2, cancelled_jobs: 1,
      priced_jobs: 4, priced_success_jobs: 3, priced_failed_jobs: 1,
      unknown_jobs: 1, unknown_success_jobs: 0, unknown_failed_jobs: 1,
      total_spend: 7.0, success_spend: 4.0, failed_spend: 3.0, cancelled_spend: 5.0,
      total_spend_per_success: 7.0 / 3, avg_cost_per_job: 1.75, avg_cost_per_success: 4.0 / 3, avg_cost_per_failed: 3.0,
    },
    daily_job_cost: combinedDaily,
    pipeline_daily_cost: { coding: codingDaily, fast: fastDaily },
    presets: [
      {
        name: "coding",
        jobs: { total: 5, active: 0, done: 2, failed: 2, cancelled: 1 },
        run_millis: 120_000,
        runs: 4, tokens: 30_000, cost: 6.0, has_cost: true, cost_unknown: 1, merged_prs: 2,
        job_cost: {
          finished_jobs: 4, success_jobs: 2, failed_jobs: 2, cancelled_jobs: 1,
          priced_jobs: 3, priced_success_jobs: 2, priced_failed_jobs: 1,
          unknown_jobs: 1, unknown_success_jobs: 0, unknown_failed_jobs: 1,
          total_spend: 6.0, success_spend: 3.0, failed_spend: 3.0, cancelled_spend: 5.0,
          total_spend_per_success: 3.0, avg_cost_per_job: 2.0, avg_cost_per_success: 1.5, avg_cost_per_failed: 3.0,
        },
      },
      {
        name: "fast",
        jobs: { total: 1, active: 0, done: 1, failed: 0, cancelled: 0 },
        run_millis: 45_000,
        runs: 1, tokens: 10_000, cost: 1.0, has_cost: true, cost_unknown: 0, merged_prs: 1,
        job_cost: {
          finished_jobs: 1, success_jobs: 1, failed_jobs: 0, cancelled_jobs: 0,
          priced_jobs: 1, priced_success_jobs: 1, priced_failed_jobs: 0,
          unknown_jobs: 0, unknown_success_jobs: 0, unknown_failed_jobs: 0,
          total_spend: 1.0, success_spend: 1.0, failed_spend: 0, cancelled_spend: 0,
          total_spend_per_success: 1.0, avg_cost_per_job: 1.0, avg_cost_per_success: 1.0, avg_cost_per_failed: null,
        },
      },
    ],
    pipeline_timings: [
      {
        pipeline: "coding",
        overall: {
          total: { count: 4, total_millis: 480_000, avg_millis: 120_000, median_millis: 60_000 },
          successful: { count: 2, total_millis: 180_000, avg_millis: 90_000, median_millis: 60_000 },
          failed: { count: 2, total_millis: 300_000, avg_millis: 150_000, median_millis: 120_000 },
        },
        steps: [
          {
            step: "implement",
            timing: {
              total: { count: 4, total_millis: 320_000, avg_millis: 80_000, median_millis: 50_000 },
              successful: { count: 2, total_millis: 120_000, avg_millis: 60_000, median_millis: 50_000 },
              failed: { count: 2, total_millis: 200_000, avg_millis: 100_000, median_millis: 90_000 },
            },
          },
          {
            step: "review",
            timing: {
              total: { count: 2, total_millis: 160_000, avg_millis: 80_000, median_millis: 60_000 },
              successful: { count: 2, total_millis: 160_000, avg_millis: 80_000, median_millis: 60_000 },
              failed: { count: 0, total_millis: 0, avg_millis: null, median_millis: null },
            },
          },
        ],
      },
      {
        pipeline: "fast",
        overall: {
          total: { count: 1, total_millis: 45_000, avg_millis: 45_000, median_millis: 45_000 },
          successful: { count: 1, total_millis: 45_000, avg_millis: 45_000, median_millis: 45_000 },
          failed: { count: 0, total_millis: 0, avg_millis: null, median_millis: null },
        },
        steps: [
          {
            step: "implement",
            timing: {
              total: { count: 1, total_millis: 45_000, avg_millis: 45_000, median_millis: 45_000 },
              successful: { count: 1, total_millis: 45_000, avg_millis: 45_000, median_millis: 45_000 },
              failed: { count: 0, total_millis: 0, avg_millis: null, median_millis: null },
            },
          },
        ],
      },
    ],
    step_timings: [
      {
        step: "implement",
        timing: {
          total: { count: 5, total_millis: 365_000, avg_millis: 73_000, median_millis: 50_000 },
          successful: { count: 3, total_millis: 165_000, avg_millis: 55_000, median_millis: 45_000 },
          failed: { count: 2, total_millis: 200_000, avg_millis: 100_000, median_millis: 90_000 },
        },
      },
    ],
  });

  await mountDashboard(context, stats);

  // Overview shows the 4 job-cost tiles + Cost per job over time chart + Pipeline & step timing.
  const overview = document.querySelector("#panel-overview");
  assert.match(overview.textContent, /Total spend \/ successful job.*\$2\.33/);
  assert.match(overview.textContent, /Avg cost \/ job.*\$1\.75.*1 cancelled excl\..*1 unpriced left out/);
  assert.match(overview.textContent, /Avg cost \/ successful job.*\$1\.33/);
  assert.match(overview.textContent, /Avg cost \/ failed job.*\$3\.00/);

  const costChart = overview.querySelector('[aria-labelledby="cost-per-job-chart"]');
  assert.ok(costChart, "Cost per job over time chart renders on Overview");
  // Isolated single point on coding's avg_cost_per_failed renders as a dot, not a polyline dropping to $0.
  const pipelineSelect = overview.querySelector('select[aria-label="Pipeline filter"]');
  assert.ok(pipelineSelect);
  await act(async () => {
    pipelineSelect.value = "coding";
    pipelineSelect.dispatchEvent(new window.Event("change", { bubbles: true }));
  });
  // On coding, day 2 (2026-11-28) has null values; total_spend_per_success connects day 1 ($2.00) directly to day 3 ($4.00) with NO y=100 point!
  const polylines = [...costChart.querySelectorAll("svg.chart-lines polyline")];
  assert.ok(polylines.length >= 3);
  for (const poly of polylines) {
    assert.doesNotMatch(poly.getAttribute("points"), /,100(\s|$)/, "sparse polyline must not drop to $0 on gap days");
  }
  assert.ok(costChart.querySelectorAll(".chart-dot").length >= 7);

  // Hovering day 3 shows all 4 metrics and job counts.
  const cols = costChart.querySelectorAll(".chart-column");
  await act(async () => cols[2].dispatchEvent(new window.MouseEvent("mouseover", { bubbles: true })));
  const tooltipText = costChart.querySelector(".chart-tooltip")?.textContent || "";
  assert.match(tooltipText, /\$4\.00/);
  assert.match(tooltipText, /\$2\.00/);
  assert.match(tooltipText, /\$1\.00/);
  assert.match(tooltipText, /\$3\.00/);
  assert.match(tooltipText, /1 ok · 2 failed/);
  assert.match(tooltipText, /Cancelled \(excl\.\).*1/);

  // Toggle Cumulative mode on cost chart.
  const cumBtn = [...overview.querySelectorAll('[aria-label="Cost trend mode"] button')].find(b => b.textContent === "Cumulative");
  await act(async () => cumBtn.click());
  await act(async () => cols[1].dispatchEvent(new window.MouseEvent("mouseover", { bubbles: true })));
  assert.match(costChart.querySelector(".chart-tooltip")?.textContent || "", /Total \/ successful.*\$2\.00/);

  // Pipeline & step timing section: toggles between Total / Successful / Failed.
  const timingSection = overview.querySelector('[aria-labelledby="pipeline-timing-heading"]');
  assert.ok(timingSection, "Pipeline & step timing section renders on Overview");
  assert.match(timingSection.textContent, /coding.*4 jobs.*Median 1m 0s.*Avg 2m 0s.*Total 8m 0s/);
  assert.match(timingSection.textContent, /fast.*1 job.*Median 45s/);
  const failedOutcomeBtn = [...timingSection.querySelectorAll('[aria-label="Timing outcome"] button')].find(b => b.textContent === "Failed");
  await act(async () => failedOutcomeBtn.click());
  assert.match(timingSection.textContent, /coding.*2 jobs.*Median 2m 0s.*Avg 2m 30s.*Total 5m 0s/);
  assert.match(timingSection.textContent, /fast.*No failed jobs/);

  // Toggle bar metric to Total.
  const totalMetricBtn = [...timingSection.querySelectorAll('[aria-label="Timing bar metric"] button')].find(b => b.textContent === "Total");
  await act(async () => totalMetricBtn.click());
  assert.equal(totalMetricBtn.getAttribute("aria-pressed"), "true");

  // Spending tab displays JobCost section + Spend by pipeline visual bars and all 4 per-pipeline cost columns.
  await act(async () => document.querySelector("#tab-spending").click());
  const spending = document.querySelector("#panel-spending");
  assert.ok(spending.querySelector('[aria-labelledby="cost-per-job-chart"]'));
  const pipelineCost = spending.querySelector('[aria-labelledby="spend-pipelines-table"]');
  assert.ok(pipelineCost.querySelector(".pipeline-cost-bars"));
  assert.match(pipelineCost.textContent, /coding.*2 \/ 2.*\$6\.00.*\$3\.00.*\$2\.00.*\$1\.50.*\$3\.00/);
  assert.match(pipelineCost.textContent, /fast.*1 \/ 0.*\$1\.00.*\$1\.00.*\$1\.00.*\$1\.00.*None yet/);
});
