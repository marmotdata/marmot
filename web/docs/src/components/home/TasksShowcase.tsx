import React from "react";
import Link from "@docusaurus/Link";
import Schedule from "~icons/material-symbols/schedule-outline";
import Visibility from "~icons/material-symbols/visibility-outline";
import HowToReg from "~icons/material-symbols/how-to-reg-outline";
import QueryStats from "~icons/material-symbols/query-stats";
import { CONSOLE_URL, useCloudSignedIn } from "@site/src/hooks/useCloudSignedIn";

/*
 * Marmot Tasks, a Marmot Cloud feature, in the trust section's treatment: a heading, one line and the way in beside a real drafted task,
 * then four points on one sheet. The task is a raised sheet in a sunken well over a contour field, like the problem section's picture. Facts here follow docs/Cloud/Tasks/; change them together.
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
          </div>
          <div className="mkt-pics mkt-tasks__well">
            <mm-topography seed="11" density="sparse" fade="edges"></mm-topography>
            <figure className="mkt-pic__fit mkt-tasks__shot">
              <img
                className="mkt-tasks__light"
                src="/img/home-task-parts-light.png"
                alt="A drafted task asking which listing categories drove last week's change in GMV: it starts every Monday at 09:00 UTC, looks at the catalog, knowledge, recent pipeline runs and queries, changes nothing and keeps every run's result on the task page"
                loading="lazy"
              />
              <img className="mkt-tasks__dark" src="/img/home-task-parts-dark.png" alt="" aria-hidden="true" loading="lazy" />
            </figure>
          </div>
        </div>
        <ul className="mkt-trust__points">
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
    </section>
  );
}
