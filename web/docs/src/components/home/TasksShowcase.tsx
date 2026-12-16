import React from "react";
import Link from "@docusaurus/Link";
import Schedule from "~icons/material-symbols/schedule-outline";
import Visibility from "~icons/material-symbols/visibility-outline";
import HowToReg from "~icons/material-symbols/how-to-reg-outline";
import QueryStats from "~icons/material-symbols/query-stats";
import { CONSOLE_URL, useCloudSignedIn } from "@site/src/hooks/useCloudSignedIn";

/*
 * Marmot Tasks, a Marmot Cloud feature, in the trust section's treatment: a heading, one line and the way in beside a real drafted task,
 * then four points on one sheet. Facts here follow docs/Cloud/Tasks/; change them together.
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
              An AI agent that looks into problems and proposes the fix
            </h2>
            <p className="mkt-block__lede">Describe the job in a sentence and Marmot drafts the task.</p>
            <div className="mkt-tasks__actions">
              <TryCloud />
              <Link className="mm-link" to="/docs/next/Cloud/Tasks">
                How tasks work
              </Link>
            </div>
          </div>
          <figure className="mkt-tasks__shot">
            <img
              className="mkt-tasks__light"
              src="/img/home-task-parts-light.png"
              alt="A drafted task that starts every Monday at 09:00 UTC, looks at the catalog, knowledge, recent pipeline runs and queries, changes nothing and keeps every run's result on the task page"
              loading="lazy"
            />
            <img className="mkt-tasks__dark" src="/img/home-task-parts-dark.png" alt="" aria-hidden="true" loading="lazy" />
          </figure>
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
