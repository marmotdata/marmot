import React from "react";
import Link from "@docusaurus/Link";
import TaskAlt from "~icons/material-symbols/task-alt";
import { CONSOLE_URL, useCloudSignedIn } from "@site/src/hooks/useCloudSignedIn";

/*
 * Marmot Tasks, a Marmot Cloud feature: the four parts of a task (what starts it, what it looks at, what it may change and how it tells
 * you) beside a real draft from the Kelp example, with a call to try it on Cloud. Facts here follow docs/Cloud/Tasks/; change them together.
 */

const steps = [
  {
    title: "Starts on a schedule, an event or an alert",
    text: "Run it every Monday at 09:00, when an asset changes or a pipeline run finishes, when Alertmanager, Grafana or Datadog raises an alert, or whenever someone runs it.",
  },
  {
    title: "Looks into it with your access",
    text: "The agent searches the catalog, reads knowledge and pipeline runs, and runs read-only queries under your query access, each one recorded in the query audit. Add tools to read Kubernetes logs, Grafana metrics or GitHub pull requests.",
  },
  {
    title: "Proposes changes for people to approve",
    text: "A task can roll back a workload, reconcile a Flux object or open a pull request with a fix. You choose who approves each change, and a change that can destroy data needs two people.",
  },
  {
    title: "Reports where your team works",
    text: "Every result is kept on the task’s page, and each number in it links to the query it came from. Results, failed runs and approvals can also go to a Discord or Slack channel.",
  },
];

function TryCloud(): JSX.Element {
  const signedIn = useCloudSignedIn();
  return signedIn ? (
    <a className="mm-btn mm-btn--primary" href={CONSOLE_URL}>
      Open console
    </a>
  ) : (
    <a className="mm-btn mm-btn--primary" href="https://cloud.marmotdata.io/signup">
      Try Tasks on Marmot Cloud
    </a>
  );
}

export default function TasksShowcase(): JSX.Element {
  return (
    <section className="mkt-block mkt-block--rule mkt-tasks" aria-labelledby="tasks">
      <div className="mm-container">
        <div className="mkt-tasks__intro">
          <div className="mkt-tasks__head">
            <p className="mkt-tasks__eyebrow">
              <TaskAlt aria-hidden="true" />
              Marmot Tasks
            </p>
            <h2 className="mkt-tasks__title" id="tasks">
              An AI agent for the jobs around your data, <span>on a schedule or when something happens</span>
            </h2>
            <p className="mkt-tasks__lede">
              Describe a job in a sentence, such as a weekly check on what drove a change in revenue, and Marmot drafts the task for you to
              review. It investigates with the catalog, your data and the systems around them, and reports back with every figure linked to its
              query. Tasks is part of Marmot Cloud, on every plan including Free.
            </p>
            <div className="mkt-tasks__links">
              <TryCloud />
              <Link className="mm-link" to="/docs/next/Cloud/Tasks">
                How tasks work
              </Link>
            </div>
          </div>
          <figure className="mkt-tasks__shot">
            <img
              className="mkt-tasks__light"
              src="/img/cloud-create-task-review-light.png"
              alt="A drafted task named Weekly GMV check: it starts every Monday at 09:00 UTC, looks at the catalog, knowledge, recent pipeline runs and queries, changes nothing and keeps every run's result on the task page"
              loading="lazy"
            />
            <img className="mkt-tasks__dark" src="/img/cloud-create-task-review-dark.png" alt="" aria-hidden="true" loading="lazy" />
          </figure>
        </div>

        <ol className="mkt-tasks__steps">
          {steps.map((s, i) => (
            <li key={s.title}>
              <span className="mkt-tasks__num" aria-hidden="true">
                {i + 1}
              </span>
              <h3>{s.title}</h3>
              <p>{s.text}</p>
            </li>
          ))}
        </ol>
      </div>
    </section>
  );
}
