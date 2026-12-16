import React from "react";
import Link from "@docusaurus/Link";
import TaskAlt from "~icons/material-symbols/task-alt";

/*
 * Marmot Tasks: the agent that works on the knowledgehouse in the background. Shown as the step
 * after querying: the same governed queries, asked once and answered on a schedule or when
 * something changes. The pictures are a real run (the answer, then the query behind one of its
 * figures), so the claim "every number has a receipt" is made by the product, not the copy.
 * Facts here follow docs/Cloud/Tasks/; change them together.
 */

const steps = [
  {
    title: "Ask it like you’d ask a colleague",
    text: "Write the question in plain words, or start from a task Marmot suggests from your own tables, such as a freshness check on the ones your reports read.",
  },
  {
    title: "It queries the way your team does",
    text: "The agent searches the catalog, reads the schemas and runs read-only SQL through Marmot’s query engine, as you, checked on every call and recorded in the query audit.",
  },
  {
    title: "Every number links to its query",
    text: "The agent never types a figure. Marmot fills each one in from a stored query result and links it to the query, row and column it came from.",
  },
];

function Shot({ name, alt, className }: { name: string; alt: string; className: string }): JSX.Element {
  return (
    <figure className={`mkt-tasks__shot ${className}`}>
      <img className="mkt-tasks__light" src={`/img/${name}-light.png`} alt={alt} loading="lazy" />
      <img className="mkt-tasks__dark" src={`/img/${name}-dark.png`} alt="" aria-hidden="true" loading="lazy" />
    </figure>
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
              Ask your data once <span>and get the answer every Monday</span>
            </h2>
            <p className="mkt-tasks__lede">
              Tasks puts an AI agent to work on the same governed queries your team already runs in Marmot. Give it a question and a
              trigger, and it finds the tables, writes the SQL, runs it and answers in the background, so nobody has to keep a notebook, a cron job
              or a colleague on hand to pull the numbers.
            </p>
            <div className="mkt-tasks__links">
              <Link className="mm-link" to="/docs/next/Cloud/Tasks">
                How tasks work
              </Link>
              {/* Launch post is temporarily a draft; restore this link when it is republished.
              <Link className="mm-link" to="/blog/marmot-tasks">
                Read the launch post
              </Link>
              */}
            </div>
          </div>
          <div className="mkt-tasks__pics">
            <Shot
              name="tasks-run-result"
              className="mkt-tasks__shot--result"
              alt="A completed run of the Weekly returns check task: Kenya Peaberry is returned at 40.0% of units ordered against 6.0% for the rest of the range, with a table of units ordered and returned per coffee"
            />
            <Shot
              name="tasks-run-trace"
              className="mkt-tasks__shot--trace"
              alt="The query behind the 40.0% figure: the SQL the agent ran on coffee-sales, with a link to open it in the query audit"
            />
          </div>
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
