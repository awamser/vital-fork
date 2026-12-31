import React from "react";
import { mount } from "./dom";
import "./app.css";
const root = document.querySelector<HTMLElement>("#app")!;
type Obs = {
  ID: string;
  Signal: string;
  Code: string;
  Measured: number;
  Released: number;
  Unit: string;
  Value: number;
  Version: string;
};
type Rule = {
  Rule: string;
  Excluded: string;
  Alert: null | { At: number; Evidence: string[] };
};
type Match = {
  Label: string;
  ID: string;
  Distance: number;
  Events: Obs[];
  Diff: { At: number; Active: Obs; Reference: Obs; Delta: number }[];
};
type Branch = {
  Result: Rule;
  Engine: string;
  Hash: string;
  Ablations: Rule[];
};
type Scenario = { Label: string; Events: Obs[]; Rules: Rule[]; Hash: string };
type Investigation = {
  Plan: { Action: string; Signal: string; Delay: number; Count: number };
  Title: string;
  Text: string;
  Evidence: string[] | null;
  Changes: { Baseline: Obs; Current: Obs; Delta: number; Qualifies: boolean }[] | null;
  Scenario: Scenario | null;
};
type Run = {
  Board?: InvestigationBoard;
  Warning?: string;
  Investigation?: Investigation;
  ID: string;
  Backend: string;
  Gap: number | null;
  Branches: Branch[];
  Trace: {
    Provider: string;
    Mode: string;
    Tool: string;
    RunID: string;
    Millis: number;
    Status: number;
  }[];
  Citations: string[] | null;
};
type Replay = {
  Chart: Note[];
  TeamMode: string;
  IDs: string[];
  Labels: string[];
  Case: string;
  Cursor: number;
  Source: string;
  Snapshot: string;
  Events: Obs[];
  Preferred: string;
  Agent: string;
  Backend: string;
  Search: string;
  Matches: { At: number; Message: string; Hits: Match[] };
  Rules: Rule[];
  Recognized: number | null;
  History: { ID: string; Cutoff: number; Action: string; Backend: string }[];
  Run?: Run;
  Warning?: string;
  Notice?: string;
};
const prompts = {
  Changes: "What changed since admission?",
  Timing: "What if the 10:00 readings arrived immediately?",
  Omit: "When would we alert without heart rate?",
  Inspect: "What did we know?",
  Similar: "Which cases look similar?",
  Compare: "Compare the rules from admission",
  Ablate: "Which signal mattered most?",
};
const names: Record<string, string> = {
  hr: "Heart rate",
  rr: "Respiratory rate",
  sbp: "Systolic BP",
  temp: "Temperature",
  wbc: "White cell count",
};
const unit: Record<string, string> = {
  hr: "beats/min",
  rr: "breaths/min",
  sbp: "mmHg",
  temp: "°C",
  wbc: "×10⁹/L",
};
// Minutes after measurement before a value is shown as out of date.
const freshness: Record<string, number> = { hr: 90, rr: 90, sbp: 90, temp: 240, wbc: 720 };
const signals = Object.keys(names);
const fmt = (t: number) => String(8 + Math.floor(t / 60)).padStart(2, "0") + ":" + String(t % 60).padStart(2, "0");
const delta = (v: number) => (v > 0 ? "+" + v : String(v));
const alert = (r: Rule) => (r.Alert ? fmt(r.Alert.At) : "No alert by cutoff");
let data: Replay,
  selected = "",
  point = "",
  action = "",
  error = "",
  busy = false,
  playing = false,
  speed = 5,
  generation = 0,
  archive = false;
let draft = "",
  question = "",
  hypothetical = false;
type Turn = { id: string; question: string; summary: string };
let turns: Turn[] = [];
function scenario() {
  return data?.Run?.Investigation?.Scenario;
}
function visibleEvents() {
  return (hypothetical && scenario()?.Events) || data.Events;
}
function visibleRules() {
  return (hypothetical && scenario()?.Rules) || data.Rules;
}
function toggleScenario(show: boolean) {
  point = "";
  selected = "";
  hypothetical = show;
  draw();
}
function ask(text: string) {
  if (busy || !text.trim()) return;
  const prev = data.Run?.ID || turns.at(-1)?.id || "";
  draft = "";
  const field = document.querySelector<HTMLTextAreaElement>("#question");
  if (field) field.value = "";
  load({ Question: text.trim(), Previous: prev });
}
let pendingRequest: AbortController | undefined;
let timer: number | undefined;
const getMatch = () => data.Matches.Hits.find((x) => x.ID === selected);
function stop() {
  playing = false;
  window.clearTimeout(timer);
}
function play() {
  if (playing) {
    stop();
    draw();
    return;
  }
  playing = true;
  advance();
}
function advance() {
  if (!playing) return;
  load({ Cursor: data.Cursor === 720 ? 0 : Math.min(720, data.Cursor + speed) }, true);
}
async function load(change: Record<string, unknown> = {}, auto = false) {
  const seq = ++generation;
  document.body.classList.remove("seeking");
  if (!auto) stop();
  busy = true;
  source = "";
  teamPending =
    change.Action === "Investigate" ||
    Boolean(
      change.Question &&
      /hypothes|deteriorat|investigat|possible cause|what could explain/i.test(String(change.Question)),
    );
  if (teamPending) role = 0;
  error = "";
  point = "";
  selected = "";
  archive = !!change.Run;
  hypothetical = false;
  question = String(change.Question || "");
  if (!question && !change.Action) {
    turns = [];
    draft = "";
  }

  action = String(change.Action || "");
  if (data) {
    const t = Number(change.Cursor ?? data.Cursor);
    const switched = change.Case && change.Case !== data.Case;
    if (switched || t !== data.Cursor) turns = [];
    priorBoards = switched ? [] : priorBoards.filter((x) => x.cursor <= t);
    const body = {
      Preferred: data.Preferred,
      Case: data.Case,
      Cursor: t,
      ...change,
    };
    data = {
      ...data,
      Cursor: t,
      Chart: switched ? [] : data.Chart.filter((n) => n.Released <= t),
      Events: switched ? [] : data.Events.filter((e) => e.Released <= t),
      Rules: [],
      Recognized: null,
      Run: undefined,
      Matches: { At: 0, Message: "", Hits: [] },
      Warning: "",
      Notice: "",
    };
    draw();
    await request(seq, body);
  } else await request(seq);
  if (seq === generation && playing && !error) {
    if (data.Cursor === 720) {
      stop();
      draw();
    } else timer = window.setTimeout(advance, 800);
  }
}
async function replay(body?: unknown): Promise<Replay> {
  pendingRequest?.abort();
  pendingRequest = new AbortController();
  const resp = await fetch(
    "/api/replay",
    body
      ? {
          method: "POST",
          signal: pendingRequest.signal,
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        }
      : {},
  );
  if (!resp.ok) throw Error();
  return resp.json();
}
async function request(seq: number, body?: unknown) {
  try {
    const result = await replay(body);
    if (seq !== generation) return;
    data = result;
    if (data.Run?.Board) {
      role = 0;
      priorBoards = [
        { cursor: data.Cursor, id: data.Run.ID, board: data.Run.Board },
        ...priorBoards.filter((p) => p.cursor !== data.Cursor && data.History.some((h) => h.ID === p.id)),
      ].slice(0, 10);
    }
    const inv = data.Run?.Investigation;
    if (inv && data.Run) {
      action = inv.Plan.Action;
      if (!question) question = inv.Title;
      turns = [...turns, { id: data.Run.ID, question, summary: inv.Text }].slice(-10);
      hypothetical = !!inv.Scenario;
    }
    if (action === "Similar") selected = data.Matches.Hits[0]?.ID || "";
    if (inv || data.Notice)
      requestAnimationFrame(() => {
        if (seq !== generation) return;
        const panel = document.querySelector(data.Run?.Board ? "#investigation" : ".agent");
        if (panel && panel.getBoundingClientRect().top < -40)
          panel.scrollIntoView({ block: "start", behavior: "smooth" });
      });
  } catch {
    if (seq === generation) {
      stop();
      error = "Replay unavailable. Retry the request or check the Fly service.";
    }
  }
  if (seq === generation) {
    busy = false;
    teamPending = false;
    draw();
  }
}
function focusPoint(id: string) {
  point = id;
  const m = data.Matches.Hits.find((m) => m.Events.some((e) => e.ID === id));
  if (m || !visibleEvents().some((e) => e.ID === id)) hypothetical = false;
  if (m) selected = m.ID;
  draw();
  requestAnimationFrame(() =>
    document.querySelector("#signals")?.scrollIntoView({ block: "nearest", behavior: "smooth" }),
  );
}
const paths = {
  fork: "M6 4v7c0 3 2 4 6 4s6-2 6-6V4M12 15v6M4 4h4M16 4h4",
  clock: "M12 7v5l3 2M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0",
  play: "M6 4l13 8-13 8z",
  pause: "M8 5v14M16 5v14",
  rewind: "M11 6l-8 6 8 6zM21 6l-8 6 8 6z",
  reset: "M3 10a9 9 0 1 1 2 8M3 4v6h6",
  download: "M12 3v12M7 10l5 5 5-5M4 16v4h16v-4",
  pulse: "M2 12h5l3-8 4 16 3-8h5",
  layers: "M2 7l10-5 10 5-10 5zM2 12l10 5 10-5M2 17l10 5 10-5",
  agent: "M11 3c0 6-3 9-9 9 6 0 9 3 9 9 0-6 3-9 9-9-6 0-9-3-9-9M19 2v5M16.5 4.5h5",
  arrow: "M5 12h14M14 7l5 5-5 5",
  ledger: "M4 3h16v18H4zM8 8h8M8 12h8M8 16h4",
};
function Icon({ n }: { n: keyof typeof paths }) {
  return (
    <svg
      width="18"
      height="18"
      viewBox="0 0 24 24"
      fill={n === "play" ? "currentColor" : "none"}
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d={paths[n]} />
    </svg>
  );
}
function Cite({ id, recorded = false }: { id: string; recorded?: boolean }) {
  return (
    <button
      className={"cite " + (point === id ? "selected" : "")}
      onClick={() => {
        if (recorded) hypothetical = false;
        focusPoint(id);
      }}
    >
      {id}
    </button>
  );
}
function Times({ ev }: { ev: Obs }) {
  return (
    <span>
      Measured {fmt(ev.Measured)} · Released {fmt(ev.Released)} UTC
    </span>
  );
}
function Timeline() {
  const t = data.Cursor;
  return (
    <section className="card timeline">
      <div className="controls row">
        <div className="clock">
          <span>Replay time</span>
          <strong>
            <span className="time">{fmt(t)}</span> <small>UTC</small>
          </strong>
        </div>
        <button
          title="Rewind 15 minutes"
          aria-label="Rewind 15 minutes"
          onClick={() => load({ Cursor: Math.max(0, t - 15) })}
        >
          <Icon n="rewind" />
        </button>
        <button id="play" className="primary" onClick={play}>
          <Icon n={playing ? "pause" : "play"} />
          {playing ? "Pause" : "Play"}
        </button>
        <select
          aria-label="Playback speed"
          title="Minutes per step"
          value={speed}
          onChange={(e) => {
            speed = Number(e.currentTarget.value);
            draw();
          }}
        >
          {[1, 5, 15, 30].map((v) => (
            <option key={v} value={v}>
              {v}×
            </option>
          ))}
        </select>
        <button className="plain" onClick={() => load({ Cursor: 0 })}>
          <Icon n="reset" />
          Reset
        </button>
        <div className="scrub">
          <input
            id="cursor"
            aria-label="Replay time"
            type="range"
            min="0"
            max="720"
            step="1"
            defaultValue={t}
            style={{
              background: "linear-gradient(to right,#0f508a " + t / 7.2 + "%,#dfe4ee " + t / 7.2 + "%)",
            }}
            onInput={(e) => {
              stop();
              const v = Number(e.currentTarget.value);
              document.querySelector(".clock strong span")!.textContent = fmt(v);
              document.body.classList.add("seeking");
            }}
          />
          <div>
            {[0, 120, 240, 360, 480, 600, 720].map((v) => (
              <button key={v} onClick={() => load({ Cursor: v })}>
                {fmt(v)}
              </button>
            ))}
          </div>
        </div>
      </div>
      <div className="steps row">
        <span>Jump to</span>
        {[130, 135, 180, 300].map((v) => (
          <button key={v} className={v === t ? "active" : ""} onClick={() => load({ Cursor: v })}>
            {fmt(v)}
          </button>
        ))}
        <span className="right">01 Dec 2026 · 12-hour encounter</span>
      </div>
    </section>
  );
}
function ext() {
  return Math.max(180, Math.ceil(data.Cursor / 60) * 60);
}
function bounds(sig: string) {
  return ({ hr: [70, 140], rr: [12, 36], sbp: [80, 140], temp: [35, 40], wbc: [4, 18] } as Record<string, number[]>)[sig];
}
function makeChart(sig: string) {
  const series = visibleEvents().filter((e) => e.Signal === sig),
    ref = getMatch()?.Events.filter((e) => e.Signal === sig) || [];
  const last = [...series].sort((a, b) => a.Measured - b.Measured || a.Released - b.Released).at(-1),
    fresh = last && data.Cursor - last.Measured <= freshness[sig];
  const end = ext(),
    [lo, hi] = bounds(sig),
    x = (t: number) => (t / end) * 600,
    y = (v: number) => 76 - ((v - lo) / (hi - lo)) * 68;
  const points = (rows: Obs[]) => rows.map((e) => x(e.Released) + "," + y(e.Value)).join(" ");
  const step = end > 360 ? 120 : 60;
  const ticks = Array.from({ length: Math.floor(end / step) + 1 }, (_, i) => i * step);
  return (
    <div className="chart" key={sig}>
      <div className="metric">
        <strong>{names[sig]}</strong>
        <div>
          {fresh ? last.Value : "—"} <small>{unit[sig]}</small>
        </div>
        <span>
          {!series.length && hypothetical
            ? "Excluded from scenario"
            : fresh
              ? "as of " + fmt(last.Released)
              : "No fresh value"}
        </span>
      </div>
      <div className="plot">
        <svg viewBox="0 0 600 84" width="100%" height="100%" preserveAspectRatio="none" aria-hidden="true">
          <defs>
            <linearGradient id={sig} x1="0" x2="0" y1="0" y2="1">
              <stop stopColor="#187bd6" stopOpacity=".18" />
              <stop offset="100%" stopColor="#187bd6" stopOpacity=".015" />
            </linearGradient>
          </defs>
          {[8, 42, 76].map((v) => (
            <path key={v} stroke="#e6e8ef" d={"M0 " + v + "H600"} />
          ))}
          {ticks.map((t) => (
            <path key={t} stroke="#e6e8ef" d={"M" + x(t) + " 0V84"} />
          ))}
          {series.length > 1 && (
            <polygon
              points={x(series[0].Released) + ",84 " + points(series) + " " + x(series[series.length - 1].Released) + ",84"}
              fill={"url(#" + sig + ")"}
            />
          )}
          <polyline points={points(series)} className="line" />
          <polyline points={points(ref)} className="line ref" />
        </svg>
        <i className="cursor" style={{ left: x(data.Cursor) / 6 + "%" }} />
        {visibleRules().map(
          (r, i, all) =>
            r.Alert &&
            // Rules that fire together share one line and one label.
            all.findIndex((o) => o.Alert?.At === r.Alert!.At) === i && (
              <i key={r.Rule} className={"mark " + r.Rule} style={{ left: x(r.Alert.At) / 6 + "%" }}>
                {sig === "hr" && <b>{all.filter((o) => o.Alert?.At === r.Alert!.At).map((o) => o.Rule).join(" ")}</b>}
              </i>
            ),
        )}
        {[hi, lo].map((v, i) => (
          <span key={v} className="y" style={{ top: i ? "90%" : "9%" }}>
            {v}
          </span>
        ))}
        {sig === "wbc" &&
          ticks.map((t) => (
            <span key={t} className="x" style={{ left: x(t) / 6 + "%" }}>
              {fmt(t)}
            </span>
          ))}
        {[...ref, ...series].map((e) => (
          <button
            key={e.ID}
            aria-label={e.ID + " " + e.Value + " measured " + fmt(e.Measured) + " released " + fmt(e.Released)}
            onClick={() => focusPoint(e.ID)}
            style={{
              left: x(e.Released) / 6 + "%",
              top: y(e.Value) / 0.84 + "%",
            }}
            className={"dot " + (ref.includes(e) ? "other " : "") + (e.ID === point ? "pick" : "")}
          >
            <span className="tip">
              {e.ID} · {e.Value} {unit[sig]}
              <br />
              <Times ev={e} />
            </span>
          </button>
        ))}
      </div>
    </div>
  );
}
function matchDescription(m: Match) {
  const diff = m.Diff.slice(-signals.length).filter((d) => d.Delta !== 0);
  return diff.length === 0
    ? "Same readings at this time"
    : diff
        .map(
          (d) =>
            (({ hr: "HR", rr: "RR", sbp: "BP", temp: "Temp", wbc: "WBC" }) as Record<string, string>)[d.Reference.Signal] + " " + delta(d.Delta),
        )
        .join(" · ");
}
function Similar() {
  const m = getMatch();
  return (
    <section className="card side">
      <div className="row">
        <Icon n="layers" />
        <h2>Similar trajectories</h2>
        <span className="tag right">{data.Search}</span>
      </div>
      <p>Window ending {fmt(data.Matches.At)} UTC · Euclidean distance</p>
      <p className="note">Each reference is a different fictional patient. Smaller distances mean closer matches.</p>
      {data.Matches.Message && <p>{data.Matches.Message}</p>}
      {data.Matches.Hits.map((h) => (
        <button
          key={h.ID}
          className={"hit " + (h === m ? "chosen" : "")}
          onClick={() => {
            point = "";
            hypothetical = false;
            selected = h === m ? "" : h.ID;
            draw();
          }}
        >
          <span className="radio" />
          <span className="hitname">
            {h.Label}
            <small>{matchDescription(h)}</small>
          </span>
          <b>{h.Distance.toFixed(3)}</b>
        </button>
      ))}
      {m ? (
        <div className="diff">
          <strong>Reference minus active at {fmt(data.Matches.At)}</strong>
          {m.Diff.slice(-signals.length).map((x) => (
            <div className="row" key={x.Reference.ID}>
              <span>{names[x.Reference.Signal]}</span>
              <b>
                {delta(x.Delta)} {unit[x.Reference.Signal]}
              </b>
              <Cite id={x.Reference.ID} />
            </div>
          ))}
          <details id="diff">
            <summary>All samples &amp; source IDs</summary>
            {m.Diff.map((x, i) => (
              <div key={i}>
                {fmt(x.At)} · {delta(x.Delta)} {unit[x.Reference.Signal]} <Cite id={x.Active.ID} />{" "}
                <Cite id={x.Reference.ID} />
              </div>
            ))}
          </details>
        </div>
      ) : (
        data.Matches.Hits.length > 0 && <p className="hint">Select a case to overlay its released observations.</p>
      )}
    </section>
  );
}
const ruleText = [
  "Any threshold · HR ≥120, RR ≥30, BP ≤90",
  "2 changes from admission · HR +20, RR +6, BP −15",
  "2 SIRS limits · HR >90, RR >20, temp >38 or <36, WBC >12 or <4 · Not a diagnosis",
];
function Recognition() {
  if (data.Recognized == null) return null;
  const met = data.Rules[2]?.Alert?.At,
    gap = met == null ? 0 : data.Recognized - met;
  return (
    <p className="recognition">
      <b>Care team first documented a sepsis concern at {fmt(data.Recognized)}.</b>{" "}
      {gap > 0 && "Rule C was met at " + fmt(met!) + ", " + gap + " minutes earlier. "}
      Fictional record. Rule C is an unvalidated screen, so an earlier match does not prove sepsis was present or missed.
    </p>
  );
}
function Rules() {
  return (
    <div className="rules">
      {visibleRules().map((r, i) => (
        <div key={r.Rule} className={"rule " + r.Rule}>
          <div className="row">
            <i />
            Rule {r.Rule} <strong className="right">{alert(r)}</strong>
          </div>
          <p>{ruleText[i]}</p>
          {r.Alert?.Evidence.map((id) => (
            <Cite key={id} id={id} />
          ))}
        </div>
      ))}
    </div>
  );
}
function download() {
  const url = URL.createObjectURL(
    new Blob(
      [
        JSON.stringify(
          {
            date: "2026-12-01",
            timezone: "UTC",
            synthetic: true,
            parameters: { cutoff: data.Cursor, case: data.Case, action },
            source: data.Source,
            snapshot: data.Snapshot,
            search: data.Search,
            agent: data.Agent,
            run: data.Run,
            matches: data.Matches,
          },
          null,
          2,
        ),
      ],
      { type: "application/json" },
    ),
  );
  const a = document.createElement("a");
  a.href = url;
  a.download = "vitalfork-" + data.Run?.ID + ".json";
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
function Answer({ r }: { r: Run }) {
  const inv = r.Investigation;
  const [a, b] = r.Branches,
    base = b.Result.Alert;
  const delays = b.Ablations.map((x) => (base && x.Alert ? x.Alert.At - base.At : null));
  const longest = Math.max(0, ...delays.map((d) => d || 0));
  const tied = b.Ablations.filter((_, i) => delays[i] === longest);
  const last = data.Events.at(-1);
  return (
    <div className="answer" aria-live="polite">
      <strong>
        {archive ? "Saved run · " : ""}
        {fmt(data.Cursor)} UTC · {r.Backend}
      </strong>
      {data.Warning && <p className="warning">{data.Warning}</p>}
      {inv && <Findings inv={inv} />}
      {!inv && action === "Inspect" && (
        <p>
          {data.Events.length} observations released.{" "}
          {last && (
            <>
              Last release at {fmt(last.Released)}, measured at {fmt(last.Measured)}.{" "}
            </>
          )}
          Unreleased readings are hidden.
          {data.Cursor >= 120 && data.Cursor < 135 ? " The scheduled 10:00 batch is still unavailable." : ""}
        </p>
      )}
      {!inv && action === "Similar" && (
        <p>
          {data.Matches.Hits[0]
            ? data.Matches.Hits[0].Label +
              " is closest at " +
              fmt(data.Matches.At) +
              ". Select a reference to inspect the differences."
            : data.Matches.Message}
        </p>
      )}
      {(action === "Compare" || action === "Ablate" || action === "Explain") && (
        <>
          <p>
            Rule A · {alert(a.Result)}
            <br />
            Rule B · {alert(b.Result)}
            <br />
            Rule C · {alert(r.Branches[2].Result)}
          </p>
          {r.Gap !== null && (
            <div className="gap">
              {r.Gap === 0
                ? "Rules A and B fired together"
                : Math.abs(r.Gap) + " min earlier with Rule " + (r.Gap > 0 ? "B" : "A")}
            </div>
          )}
        </>
      )}
      {action === "Ablate" && (
        <>
          {longest > 0 && (
            <p>
              {tied.map((x, i) => (i ? names[x.Excluded].toLowerCase() : names[x.Excluded])).join(" and ")}{" "}
              {tied.length > 1 ? "tie for the longest delay" : "has the longest delay"} at {longest} minutes.
            </p>
          )}
          {b.Ablations.map((v, i) => (
            <div className="variant" key={v.Excluded}>
              Without {v.Excluded === "sbp" ? "systolic BP" : names[v.Excluded].toLowerCase()} · {alert(v)}{" "}
              {delays[i] !== null && "(" + delta(delays[i]!) + " min)"}
              <div>
                {v.Alert?.Evidence.map((id) => (
                  <Cite key={id} id={id} />
                ))}
              </div>
            </div>
          ))}
        </>
      )}
      {r.Citations?.map((id) => (
        <Cite key={id} id={id} />
      ))}
      <details id="lineage">
        <summary>Replay inputs &amp; trace</summary>
        <p>
          {inv?.Scenario && (
            <>
              What-if input hash · {inv.Scenario.Hash}
              <br />
            </>
          )}
          Run {r.ID}
          <br />
          Computed by the hosted agent · Rules A, B and C<br />
          Engine {a.Engine} · shared input
          <br />
          {a.Hash}
        </p>
        {r.Trace?.map((t, i) => (
          <p key={i}>
            {t.Provider} · {t.Mode} · {t.Tool}
            <br />
            {t.RunID} · {t.Status} · {t.Millis} ms
          </p>
        ))}
      </details>
      <button onClick={download}>
        <Icon n="download" />
        JSON report
      </button>
    </div>
  );
}
function Findings({ inv }: { inv: Investigation }) {
  const sim = inv.Scenario;

  return (
    <>
      <p className="response">{inv.Text}</p>
      {inv.Changes?.map((c) => (
        <div key={c.Current.ID} className="change">
          <div className="row">
            <b>{names[c.Current.Signal]}</b>
            <span className="right">
              {c.Baseline.Value} → {c.Current.Value}
            </span>
            <strong>
              {delta(c.Delta)} {unit[c.Current.Signal]}
            </strong>
          </div>
          <span>
            {c.Current.Signal === "temp" || c.Current.Signal === "wbc"
              ? c.Qualifies
                ? "Counts toward Rule C"
                : "Within Rule C limits"
              : c.Qualifies
                ? "Counts toward Rule B"
                : "Below change threshold"}
          </span> <Cite id={c.Baseline.ID} />{" "}
          {c.Current.ID !== c.Baseline.ID && <Cite id={c.Current.ID} />}
        </div>
      ))}
      {sim && (
        <>
          <strong className="scenarioLabel">{sim.Label}</strong>
          <table className="results">
            <thead>
              <tr>
                <th>Rule</th>
                <th>Recorded</th>
                <th>What if</th>
              </tr>
            </thead>
            <tbody>
              {sim.Rules.map((r, j) => (
                <tr key={r.Rule}>
                  <th className={r.Rule}>{r.Rule}</th>
                  <td>{alert(data.Rules[j])}</td>
                  <td>
                    <b>{alert(r)}</b>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <button className="switch" onClick={() => toggleScenario(!hypothetical)}>
            <Icon n="fork" />
            {hypothetical ? "View recorded timeline" : "View what-if timeline"}
          </button>
          <div className="follow">
            {inv.Plan.Action === "Omit"
              ? Object.entries(names)
                  .filter(([s]) => s !== inv.Plan.Signal)
                  .map(([s, n]) => (
                    <button key={s} onClick={() => ask("What if we omit " + n + "?")}>
                      Omit {n.toLowerCase()}
                    </button>
                  ))
              : [0, 30, 60]
                  .filter((n) => n !== inv.Plan.Delay)
                  .map((n) => (
                    <button
                      key={n}
                      onClick={() =>
                        ask(
                          "What if the 10:00 " +
                            (names[inv.Plan.Signal] || "readings") +
                            " arrived " +
                            n +
                            " minutes late?",
                        )
                      }
                    >
                      {n === 0 ? "Immediate" : n + " min delay"}
                    </button>
                  ))}
          </div>
        </>
      )}
      {inv.Plan.Action === "Similar" &&
        data.Matches.Hits.map((h) => (
          <button
            key={h.ID}
            className={"quickmatch " + (h.ID === selected ? "on" : "")}
            onClick={() => {
              selected = h.ID;
              point = "";
              draw();
            }}
          >
            {h.Label} · {h.Distance.toFixed(3)}
          </button>
        ))}
      {inv.Plan.Action === "Similar" && data.Matches.Hits.length > 0 && (
        <p>Choose a visit to overlay its dashed line on the charts.</p>
      )}
      {!inv.Changes && inv.Evidence?.length && (
        <details id="sources">
          <summary>Supporting readings</summary>
          {inv.Evidence.map((id) => (
            <Cite id={id} key={id} />
          ))}
        </details>
      )}
    </>
  );
}
function Agent() {
  return (
    <section className="card side agent">
      <div className="row">
        <Icon n="agent" />
        <h2>Replay agent</h2>
        <span className="tag right">{data.Agent}</span>
      </div>
      <p>
        Ask about this visit through <b>{fmt(data.Cursor)} UTC</b>. The model receives synthetic evidence and a
        standardized question. New questions can incur charges.
      </p>
      {turns.length > (data.Run ? 1 : 0) && (
        <details id="conversation">
          <summary>Earlier in this conversation</summary>
          {turns.slice(0, data.Run ? -1 : undefined).map((t) => (
            <div className="earlier" key={t.id}>
              <b>{t.question}</b>
              <p>{t.summary}</p>
              <button onClick={() => load({ Run: t.id })}>Reopen answer</button>
            </div>
          ))}
        </details>
      )}
      {question && <div className="question">{question}</div>}
      {busy && <p role="status">Updating replay…</p>}
      {data.Notice && <p role="alert">{data.Notice}</p>}
      {data.Run?.Board ? (
        <button onClick={() => document.getElementById("investigation")?.scrollIntoView({ behavior: "smooth" })}>
          View the five reviews
        </button>
      ) : (
        data.Run && <Answer r={data.Run} />
      )}
      <form
        className="composer"
        onSubmit={(e) => {
          e.preventDefault();
          ask(draft);
        }}
      >
        <textarea
          id="question"
          aria-label="Ask the replay agent"
          placeholder={
            turns.length ? "Ask a follow-up…" : data.Chart.length ? teamQuestion : "What changed since admission?"
          }
          rows={2}
          maxLength={300}
          value={draft}
          disabled={busy && !playing}
          onFocus={() => {
            if (playing) {
              stop();
              draw();
            }
          }}
          onInput={(e) => {
            draft = e.currentTarget.value;
          }}
          onKeyDown={(e) => {
            if (
              e.key === "Enter" &&
              !e.shiftKey &&
              !e.repeat &&
              !(e.nativeEvent ?? (e as unknown as KeyboardEvent)).isComposing
            ) {
              e.preventDefault();
              ask(e.currentTarget.value);
            }
          }}
        />
        <button type="submit" className="primary" disabled={busy}>
          Ask <Icon n="arrow" />
        </button>
      </form>
      <div className="examples">
        <span>Try a question</span>
        {data.Chart.length > 0 && (
          <button className="prompt" disabled={busy} onClick={() => ask(teamQuestion)}>
            {teamQuestion}
            <Icon n="arrow" />
          </button>
        )}
        {Object.entries(prompts).map(([id, title]) => (
          <button
            id={id}
            key={id}
            disabled={busy}
            onClick={() => ask(title)}
            className={"prompt " + (data.Preferred === id ? "preferred" : "")}
          >
            {title}
            <Icon n="arrow" />
          </button>
        ))}
      </div>
    </section>
  );
}
function Ledger() {
  return (
    <details className="card fold" id="ledger">
      <summary>
        Evidence ledger <span>· {data.Events.length} recorded observations</span>
      </summary>
      <div className="scroll">
        <table>
          <thead>
            <tr>
              {["Observation", "Signal", "Measured", "Released", "Value", "LOINC", "Version"].map((v) => (
                <th key={v}>{v}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {[...data.Events, ...(getMatch()?.Events || [])].map((e) => (
              <tr key={e.ID}>
                <td>
                  <Cite id={e.ID} recorded />
                </td>
                <td>{names[e.Signal]}</td>
                <td>{fmt(e.Measured)}</td>
                <td>{fmt(e.Released)}</td>
                <td>
                  {e.Value} {e.Unit}
                </td>
                <td>{e.Code}</td>
                <td>{e.Version}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </details>
  );
}
type Note = {
  ID: string;
  Kind: string;
  Section: string;
  Title: string;
  Text: string;
  Measured: number;
  Released: number;
};
type Finding = { Text: string; IDs: string[] | null };
type Reviewer = {
  Removed?: boolean;
  Corrected?: boolean;
  Lens: { Key: string; Name: string; Question: string };
  Findings: {
    Support: Finding[] | null;
    Counter: Finding[] | null;
    Missing: string;
  };
  Sections: string[] | null;
  Branch: string;
  Error: string;
  Hash: string;
  Peer: null | { ID: string; Label: string; At: number; Difference: number[] };
};
type InvestigationBoard = {
  WorkersRemoved?: boolean;
  Corrected?: boolean;
  AI: boolean;
  Mode: string;
  Checkpoint: string;
  Hash: string;
  Reviews: Reviewer[];
  Summary: { Shared: Finding; Conflict: Finding; Unresolved: string };
};
const teamQuestion = "What could explain this patient’s deterioration?";
let role = 0,
  source = "",
  teamPending = false;
type PriorBoard = { cursor: number; board: InvestigationBoard; id: string };
let priorBoards: PriorBoard[] = [];
function launch(cursor: number) {
  draft = "";
  if (cursor !== data.Cursor) turns = [];
  load({ Cursor: cursor, Action: "Investigate" });
}
function Evidence({ item }: { item: Finding }) {
  if (!item.Text) return null;
  return (
    <div className="statement">
      {item.Text}
      <div className="evidenceButtons">
        {item.IDs?.map((id) => {
          const note = data.Chart.find((n) => n.ID === id);
          return (
            <button
              className={source === id ? "picked" : ""}
              key={id}
              title={id}
              onClick={() => {
                source = source === id ? "" : id;
                draw();
              }}
            >
              {note ? note.Title + " · " + fmt(note.Released) : id}
            </button>
          );
        })}
      </div>
      {source && item.IDs?.includes(source) && <SourceNote id={source} />}
    </div>
  );
}
function SourceNote({ id }: { id: string }) {
  const n = data.Chart.find((n) => n.ID === id);
  const v = data.Events.find((e) => e.ID === id);
  if (!n && !v) return null;
  const e = n || v!;
  return (
    <div className="sourceNote">
      <b>
        {n?.Kind || "Observation"} / {id}
      </b>
      <div>{n?.Text || (v && names[v.Signal] + " · " + v.Value + " " + unit[v.Signal])}</div>
      Recorded {fmt(e.Measured)} · Released {fmt(e.Released)}
      {v && <button onClick={() => focusPoint(id)}>Show on chart</button>}
    </div>
  );
}
function ChartNotes() {
  if (!data.Chart.length) return null;
  return (
    <details className="chartNotes" id="chartNotes">
      <summary>Chart entries · {data.Chart.length} available</summary>
      <div className="resources">
        {[...data.Chart].reverse().map((n) => (
          <div key={n.ID}>
            <b>
              {fmt(n.Released)} · {n.Title}
            </b>{" "}
            <small>
              {n.Kind} / {n.ID}
            </small>
            <div>{n.Text}</div>
            <small>
              Recorded {fmt(n.Measured)} · Released {fmt(n.Released)} UTC
            </small>
          </div>
        ))}
      </div>
    </details>
  );
}
function ReviewPanel() {
  const b = data.Run?.Board;
  if (data.Case !== data.IDs[0] || data.Source !== "Fixture") return null;
  const rep = b?.Reviews[role];
  const earlier = priorBoards
    .filter((x) => x.cursor < data.Cursor && x.board.Mode === b?.Mode)
    .sort((a, b) => b.cursor - a.cursor)[0];
  const newNotes = earlier ? data.Chart.filter((n) => n.Released > earlier.cursor) : [];
  const complete = b?.Reviews.filter((r) => !r.Error).length;
  const next = [135, 180, 240, 300].find((t) => t > data.Cursor);
  return (
    <section className="card team" id="investigation" aria-busy={teamPending}>
      <div className="row teamHead">
        <div>
          <div className="row">
            <Icon n="fork" />
            <h2>Clinical investigation</h2>
            <span className="tag">{b?.Mode || data.TeamMode}</span>
          </div>
          <p>
            {b
              ? (archive ? "Saved investigation" : "Investigation") +
                " at " +
                fmt(data.Cursor) +
                " UTC · " +
                complete +
                " of 5 reviews complete"
              : "Explore five independent perspectives using only evidence available by " + fmt(data.Cursor) + " UTC."}
          </p>
        </div>
        <div className="row right teamActions">
          {b && (
            <button onClick={download}>
              <Icon n="download" /> JSON report
            </button>
          )}
          {b && next !== undefined && complete !== 5 && (
            <button onClick={() => launch(data.Cursor)} disabled={busy}>
              Retry investigation
            </button>
          )}
          {b && next !== undefined && (
            <button className="primary" disabled={busy} onClick={() => launch(next)}>
              Investigate at {fmt(next)} <Icon n="arrow" />
            </button>
          )}
          {(!b || next === undefined) && (
            <button className="primary" disabled={busy} onClick={() => launch(data.Cursor)}>
              <Icon n="agent" />
              {teamPending ? "Investigating…" : b ? "Run again" : "Investigate causes"}
            </button>
          )}
        </div>
      </div>
      {data.TeamMode === "OpenAI · Fly Sprites" && (
        <p className="note" role="status">
          {teamPending
            ? "Running a live investigation. If you move the clock or close this tab, it continues and the result appears in Saved runs. Follow the five temporary workers in the Fly dashboard."
            : "Each new investigation requests five temporary Fly Sprites and uses OpenAI. Charges may apply. Reopening a saved run is free of new model calls."}
        </p>
      )}
      {!b && (
        <div className="lenses">
          {["Infection", "Cardiovascular", "Respiratory", "Medication effects", "Independent challenge"].map(
            (name, i) => (
              <span key={name}>
                <i>{i + 1}</i>
                {name}
              </span>
            ),
          )}
        </div>
      )}
      {teamPending && (
        <p role="status">
          Reviewing the frozen chart independently. The coordinator will compare the returned findings.
        </p>
      )}
      {b && rep && (
        <>
          {data.Run?.Warning && (
            <p className="warning" role="alert">
              {data.Run.Warning}
            </p>
          )}
          <div className="reviewLayout">
            <div className="synthesis">
              <h3>Coordinator’s synthesis</h3>
              {b.Summary.Shared.Text ? (
                <>
                  <h4>Shared evidence</h4>
                  <Evidence item={b.Summary.Shared} />
                </>
              ) : (
                <p>No shared conclusion is available.</p>
              )}
              {b.Summary.Conflict.Text && (
                <>
                  <h4>What complicates the picture</h4>
                  <Evidence item={b.Summary.Conflict} />
                </>
              )}
              {b.Summary.Unresolved && <p className="uncertainty">{b.Summary.Unresolved}</p>}
            </div>
            <div className="perspectives">
              <div className="roleTabs" aria-label="Independent investigators">
                {b.Reviews.map((r, j) => (
                  <button
                    key={r.Lens.Key}
                    aria-pressed={role === j}
                    className={role === j ? "active" : ""}
                    onClick={() => {
                      role = j;
                      source = "";
                      draw();
                    }}
                  >
                    {r.Lens.Name}
                    {r.Error ? " · unavailable" : ""}
                  </button>
                ))}
              </div>
              <h3>{rep.Lens.Question}</h3>
              {rep.Error ? (
                <p role="alert">{rep.Error}</p>
              ) : (
                <>
                  <div className="evidencePair">
                    {(["Support", "Counter"] as const).map((k) => (
                      <div key={k} className={k}>
                        <h4>{k === "Support" ? "Supporting observations" : "Counterevidence & limits"}</h4>
                        {rep.Findings[k]?.length ? (
                          rep.Findings[k]!.map((c, i) => <Evidence key={i} item={c} />)
                        ) : (
                          <p>No supporting entry for this side at the selected time.</p>
                        )}
                      </div>
                    ))}
                  </div>
                  <p className="gapNote">
                    <b>Still unknown</b> · {rep.Findings.Missing}
                  </p>
                  {rep.Peer && (
                    <button
                      className="peerLink"
                      onClick={() => {
                        selected = rep.Peer!.ID;
                        draw();
                        document.getElementById("signals")?.scrollIntoView({
                          block: "nearest",
                          behavior: "smooth",
                        });
                      }}
                    >
                      Compare with {rep.Peer.Label} at {fmt(rep.Peer.At)} <Icon n="arrow" />
                    </button>
                  )}
                </>
              )}
            </div>
          </div>
          {earlier && (
            <details id="evolution" className="evolution" open>
              <summary>
                Since {fmt(earlier.cursor)} · {newNotes.length} new chart entries
              </summary>
              <div className="evolutionInner">
                <div>
                  <b>Earlier synthesis · {fmt(earlier.cursor)}</b>
                  <p>
                    {earlier.board.Summary.Shared.Text || "No shared finding."} {earlier.board.Summary.Conflict.Text}
                  </p>
                  <button onClick={() => load({ Cursor: earlier.cursor, Run: earlier.id })}>
                    Reopen {fmt(earlier.cursor)} investigation
                  </button>
                </div>
                <div>
                  <b>New evidence through {fmt(data.Cursor)}</b>
                  {newNotes.map((n) => (
                    <p key={n.ID}>
                      {fmt(n.Released)} · {n.Text}
                    </p>
                  ))}
                </div>
              </div>
            </details>
          )}
          <details id="teamTrace" className="teamTrace">
            <summary>Investigator activity &amp; provenance</summary>
            <p>
              {data.Run!.Backend} · Checkpoint {b.Checkpoint} · Shared input <code>{b.Hash}</code>
            </p>
            {b.WorkersRemoved && (
              <p>
                <b>5 temporary Sprites removed</b> · Fly confirmed cleanup for this run.
              </p>
            )}
            {b.Reviews.map((r, i) => (
              <p key={r.Branch}>
                <b>{r.Lens.Name}</b> · <code>{r.Branch}</code> · {data.Run!.Trace[i].Millis} ms ·{" "}
                {r.Error || r.Sections?.join(", ")}
                {r.Corrected && " · Draft retried"}
                {!b.WorkersRemoved && r.Removed && " · Removed"}
              </p>
            ))}
            <p>
              Coordinator · {data.Run!.Trace.at(-1)?.Millis} ms · {data.Search}
              {b.Corrected && " · Draft retried"}
            </p>
          </details>
        </>
      )}
      <div className="teamFoot">
        <ChartNotes />
        <span>AI drafts · Check each claim against its sources · Synthetic only · Not for patient care</span>
      </div>
    </section>
  );
}

function Dashboard() {
  const ref = getMatch();
  const sim = scenario();
  return (
    <>
      <header>
        <div className="wrap row">
          <div className="logo">
            <Icon n="fork" />
          </div>
          <h1>
            Vital<b>Fork</b> <span>/</span> <em>Clinical replay</em>
          </h1>
          <div className="right badges">
            <span className="tag synthetic">Synthetic data</span>
            <span className="tag">
              <i />
              {data.Run?.Backend ?? data.Backend}
            </span>
            <span className="tag">{data.Run?.Board?.Mode || data.TeamMode}</span>
          </div>
        </div>
      </header>
      <main className="wrap">
        <div className="case row">
          <select
            aria-label="Select synthetic encounter"
            value={data.Case}
            onChange={(e) => load({ Case: e.currentTarget.value })}
          >
            {data.IDs.map((id, i) => (
              <option key={id} value={id}>
                {data.Labels[i]}
              </option>
            ))}
          </select>
          <code>#{data.Case}</code>
          <span className="right">
            {data.Source} · Snapshot <code>{data.Snapshot}</code>
          </span>
        </div>
        <Timeline />
        {error && (
          <p role="alert">
            {error} <button onClick={() => load()}>Retry</button>
          </p>
        )}
        <ReviewPanel />
        <div className="dashboard">
          <div className="stack">
            <section className="card signals" id="signals">
              <div className="row sectionHead">
                <Icon n="pulse" />
                <h2>{hypothetical ? "What-if replay" : "Released observations"}</h2>
                <span className="right legend">{hypothetical ? "Scenario" : "Active case"}</span>
                {ref && <span className="legend alt">{ref.Label}</span>}
              </div>
              {sim && (
                <div className="scenarioBar row">
                  <Icon n="fork" />
                  <b>{sim.Label}</b>
                  <div className="right">
                    <button
                      className={!hypothetical ? "chosen" : ""}
                      aria-pressed={!hypothetical}
                      onClick={() => toggleScenario(false)}
                    >
                      Recorded
                    </button>
                    <button
                      className={hypothetical ? "chosen" : ""}
                      aria-pressed={hypothetical}
                      onClick={() => toggleScenario(true)}
                    >
                      What if
                    </button>
                  </div>
                </div>
              )}
              {signals.map(makeChart)}
              <div className="axis">Release time · UTC</div>
              <Rules />
              <Recognition />
            </section>
            <Ledger />
            <details id="history" className="card fold">
              <summary>
                Saved runs <span>· {data.History.length}</span>
              </summary>
              <p>Open a run at its original cutoff to inspect its evidence.</p>
              {data.History.length === 0 && <p>Run a replay prompt to save the first comparison.</p>}
              {data.History.map((h) => (
                <button
                  key={h.ID}
                  className="prompt"
                  onClick={() => {
                    load({ Run: h.ID, Cursor: h.Cutoff });
                    action = h.Action;
                  }}
                >
                  {fmt(h.Cutoff)} · {h.Action} · {h.Backend} <code>{h.ID}</code>
                </button>
              ))}
            </details>
          </div>
          <div className="stack">
            <Agent />
            <Similar />
          </div>
        </div>
        <footer>
          Synthetic FHIR R4 · Fictional visits and alert rules. No clinical guidance or outcome predictions.
        </footer>
      </main>
    </>
  );
}
function draw() {
  const tree = data ? (
    <Dashboard />
  ) : (
    <div role="alert">
      {error}
      <button onClick={() => load()}>Retry</button>
    </div>
  );
  mount(root, tree);
  const slider = document.querySelector<HTMLInputElement>("#cursor");
  if (slider) {
    slider.value = String(data.Cursor);
    slider.onchange = () => {
      document.body.classList.remove("seeking");
      load({ Cursor: Number(slider.value) });
    };
  }
}
load();
