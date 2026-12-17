import React from "react";
import Link from "@docusaurus/Link";
import { CONSOLE_URL, useCloudSignedIn } from "@site/src/hooks/useCloudSignedIn";
import TasksDemo from "./TasksDemo";

/*
 * Marmot Tasks, a Marmot Cloud feature, with a heading, one line and the way in beside a demo of creating a task. Creating a task plays as a raised sheet in a sunken well over a contour field, like the problem section's pictures. Facts here follow docs/Cloud/Tasks/; change them together.
 */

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
            <TasksDemo />
          </div>
        </div>
      </div>
    </section>
  );
}
