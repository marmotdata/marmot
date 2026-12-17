import React from "react";
import Link from "@docusaurus/Link";
import Schedule from "~icons/material-symbols/schedule-outline";
import Visibility from "~icons/material-symbols/visibility-outline";
import HowToReg from "~icons/material-symbols/how-to-reg-outline";
import QueryStats from "~icons/material-symbols/query-stats";
import { CONSOLE_URL, useCloudSignedIn } from "@site/src/hooks/useCloudSignedIn";
import TasksDemo from "./TasksDemo";

/*
 * Marmot Tasks, a Marmot Cloud feature, with a heading, one line, the way in and four short points beside a demo of creating a task. Creating a task plays as a raised sheet in a sunken well over a contour field, like the problem section's pictures. Facts here follow docs/Cloud/Tasks/; change them together.
 */

const points = [
  { Icon: Schedule, title: "Runs when it should", text: "On a schedule, when an asset changes or an alert fires." },
  { Icon: Visibility, title: "Works with your access", text: "Every query runs as you and is recorded in the audit." },
  { Icon: HowToReg, title: "Asks before it acts", text: "Rollbacks and pull requests wait for the approvers you choose." },
  { Icon: QueryStats, title: "Answers you can check", text: "Every figure links to the query it came from." },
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
    <section className="mkt-block mkt-block--rule" aria-labelledby="tasks">
      <div className="mm-container">
        <div className="mkt-tasks__intro">
          <div className="mkt-trust__head">
            <h2 className="mkt-trust__title" id="tasks">
              From one sentence to a pull request your team approves
            </h2>
            <p className="mkt-block__lede">An AI agent investigates with your data and plugins, on demand, on a schedule or when something breaks.</p>
            <div className="mkt-tasks__actions">
              <TryCloud />
              <Link className="mm-link" to="/docs/next/Cloud/Tasks">
                How tasks work
              </Link>
            </div>
            <ul className="mkt-tasks__points">
              {points.map(({ Icon, title, text }) => (
                <li key={title}>
                  <h3>
                    <Icon aria-hidden="true" />
                    {title}
                  </h3>
                  <p>{text}</p>
                </li>
              ))}
            </ul>
          </div>
          <div className="mkt-pics mkt-tasks__well">
            <mm-topography seed="11" density="sparse" fade="edges"></mm-topography>
            <TasksDemo />
          </div>
        </div>
      </div>
    </section>
  );
}
