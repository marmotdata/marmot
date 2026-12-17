import React, { useEffect, useRef, useState } from "react";

/*
 * Creating a task, played from the product's own elements at the app's size and scaled to fit: the job is typed into the box, Marmot drafts
 * it, and the task's four parts appear in order, ending on the pull request that waits for approval. Labels are the Cloud UI's own (TaskSteps,
 * DraftComposer) and the tool names are the plugins' own. It plays while on screen and loops; under reduced motion it rests on the finished
 * draft. Before the elements are defined the same markup shows the finished draft.
 */

const PROMPT =
  "When the GMV dashboard gets slow, find the query behind it, work out why and open a pull request with the fix.";
const WIDTH = 720;
const TYPE_FROM = 600;
const TYPE_EACH = 32;
const DRAFT_AT = TYPE_FROM + PROMPT.length * TYPE_EACH + 500;
const STEP_FROM = DRAFT_AT + 1300;
const STEP_EACH = 550;
const LOOP = STEP_FROM + 4 * STEP_EACH + 5200;

type Frame = { typed: number; drafting: boolean; steps: number };
const done: Frame = { typed: PROMPT.length, drafting: false, steps: 4 };

function frameAt(t: number): Frame {
  const typed = Math.max(0, Math.min(PROMPT.length, Math.floor((t - TYPE_FROM) / TYPE_EACH)));
  const drafting = t >= DRAFT_AT && t < STEP_FROM;
  const steps = t < STEP_FROM ? 0 : Math.min(4, 1 + Math.floor((t - STEP_FROM) / STEP_EACH));
  return { typed, drafting, steps };
}

function Step({ part, icon, heading, shown, children, footer }: {
  part: string;
  icon: string;
  heading: string;
  shown: boolean;
  children: React.ReactNode;
  footer?: React.ReactNode;
}): JSX.Element {
  return (
    <li className={`mkt-taskdemo__step${shown ? " is-shown" : ""}`}>
      <div className="mkt-taskdemo__rail">
        <span className={`mkt-taskdemo__dot is-${part}`}>
          <mm-icon name={icon}></mm-icon>
        </span>
        <span className="mkt-taskdemo__line"></span>
      </div>
      <mm-panel heading={heading} padding="default">
        <div className="mkt-taskdemo__body">{children}</div>
        {footer && <div slot="footer">{footer}</div>}
      </mm-panel>
    </li>
  );
}

function Lead({ provider, children }: { provider?: string; children: React.ReactNode }): JSX.Element {
  return (
    <p className="mkt-taskdemo__lead">
      {provider === "marmot" ? (
        <mm-logo variant="monogram" size="20" label=""></mm-logo>
      ) : provider ? (
        <mm-provider-logo provider={provider} size="20" decorative></mm-provider-logo>
      ) : null}
      {children}
    </p>
  );
}

function Chips({ items }: { items: string[] }): JSX.Element {
  return (
    <div className="mkt-taskdemo__chips">
      {items.map((i) => (
        <mm-tag key={i}>{i}</mm-tag>
      ))}
    </div>
  );
}

export default function TasksDemo(): JSX.Element {
  const box = useRef<HTMLDivElement>(null);
  const stage = useRef<HTMLDivElement>(null);
  const [ready, setReady] = useState(false);
  const [visible, setVisible] = useState(false);
  const [reduced, setReduced] = useState(false);
  const [f, setF] = useState<Frame>(done);
  const [fit, setFit] = useState({ k: 1, h: 0 });

  useEffect(() => {
    let cancelled = false;
    void Promise.all([
      import("@marmotdata/icons/define.js"),
      import("@marmotdata/elements/panel.js"),
      import("@marmotdata/elements/tag.js"),
      import("@marmotdata/elements/status-pill.js"),
      import("@marmotdata/elements/textarea.js"),
      import("@marmotdata/elements/button.js"),
      import("@marmotdata/elements/logo.js"),
      import("@marmotdata/elements/text.js"),
    ]).then(() => !cancelled && setReady(true));
    setReduced(window.matchMedia("(prefers-reduced-motion: reduce)").matches);
    const io = new IntersectionObserver(([e]) => setVisible(!!e?.isIntersecting), { threshold: 0.3 });
    if (box.current) io.observe(box.current);
    return () => {
      cancelled = true;
      io.disconnect();
    };
  }, []);

  useEffect(() => {
    if (!ready || !visible || reduced) {
      setF(done);
      return;
    }
    let start = performance.now();
    let raf = 0;
    const tick = (now: number) => {
      let t = now - start;
      if (t >= LOOP) {
        start = now;
        t = 0;
      }
      const next = frameAt(t);
      setF((p) => (p.typed === next.typed && p.drafting === next.drafting && p.steps === next.steps ? p : next));
      raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [ready, visible, reduced]);

  useEffect(() => {
    const b = box.current;
    const s = stage.current;
    if (!b || !s) return;
    const measure = () => {
      const k = Math.min(1, b.clientWidth / WIDTH);
      setFit({ k, h: s.offsetHeight * k });
    };
    const ro = new ResizeObserver(measure);
    ro.observe(b);
    ro.observe(s);
    return () => ro.disconnect();
  }, []);

  return (
    <figure
      className="mkt-taskdemo"
      ref={box}
      aria-label="Creating a task: the job is described in one sentence, Marmot drafts it, and the task starts when a Grafana alert fires, looks at Grafana, GitHub and the catalog, may open a pull request once Data platform approves, and posts to #data-help on Slack"
    >
      <div className="mkt-pic__fit mkt-taskdemo__fit" style={{ inlineSize: WIDTH * fit.k, blockSize: fit.h || undefined }}>
        <div
          className="mkt-taskdemo__stage"
          ref={stage}
          inert
          aria-hidden="true"
          style={{ inlineSize: WIDTH, transform: `scale(${fit.k})` }}
        >
          <div className="mkt-taskdemo__composer">
            <mm-textarea label="What should it take care of?" rows="3" value={PROMPT.slice(0, f.typed)}></mm-textarea>
            <div className="mkt-taskdemo__bar">
              <mm-button variant="text">Set up manually</mm-button>
              <mm-button variant="primary" loading={f.drafting ? "" : undefined}>
                Draft task
              </mm-button>
            </div>
          </div>
          <ol className="mkt-taskdemo__steps">
            <Step part="when" icon="bolt" heading="Starts" shown={f.steps >= 1}>
              <Lead provider="grafana">When a Grafana alert starts firing</Lead>
            </Step>
            <Step part="reads" icon="visibility" heading="Looks at" shown={f.steps >= 2}>
              <Lead provider="grafana">Grafana</Lead>
              <Chips items={["Query metrics"]} />
              <Lead provider="github">GitHub</Lead>
              <Chips items={["Read a file"]} />
              <Lead provider="marmot">Marmot</Lead>
              <Chips items={["Search the catalog", "Run queries"]} />
            </Step>
            <Step
              part="changes"
              icon="restart-alt"
              heading="May change"
              shown={f.steps >= 3}
              footer={
                <mm-status-pill status="warning" icon="lock">
                  Asks Analytics Engineering first
                </mm-status-pill>
              }
            >
              <Lead provider="github">Open a pull request</Lead>
              <mm-text variant="dense" tone="secondary" block>
                Only what the alert is about
              </mm-text>
            </Step>
            <Step part="results" icon="forum" heading="Tells you" shown={f.steps >= 4}>
              <Lead provider="slack">#data-help on Slack</Lead>
              <mm-text variant="dense" tone="secondary" block>
                Every run's result is also kept on the task page
              </mm-text>
            </Step>
          </ol>
        </div>
      </div>
    </figure>
  );
}
