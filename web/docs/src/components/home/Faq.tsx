import React, { useEffect } from "react";

export interface FaqItem {
  q: string;
  a: string;
}

/** What people ask about Marmot itself, for the homepage. */
export const productFaq: FaqItem[] = [
  {
    q: 'Why not give the agent a read-only database user?',
    a: 'A read-only user can read every table it has been granted, personal data included, and nothing ties its queries back to the question the agent was asked. It also tells the agent nothing about which orders table finance reports from. Through Marmot the agent picks from the catalog, each query is checked against what that agent may read, and every query is logged with who ran it and whether it was allowed.',
  },
  {
    q: 'We already have a data catalog. Why add Marmot?',
    a: 'A catalog tells people what exists. Marmot also serves that context to agents over MCP and runs their queries, so the system that knows a table holds personal data is the same one that decides who may query it. That is why we call Marmot a knowledgehouse for people and agents, with the catalog as one part of it.',
  },
  {
    q: 'What can a person or an agent see and query?',
    a: 'Only what you grant them. People sign in as themselves and agents connect with their own service accounts, and Marmot checks every query against that identity’s roles before it reaches your database. Anything they may not read is refused, and every attempt is recorded.',
  },
  {
    q: 'What is Marmot Tasks?',
    a: 'An AI agent that works on your data in the background, on Marmot Cloud. You give it a question in plain words and choose when it runs: when you press Run now, on a schedule, when the catalog changes, when a pipeline run finishes or when an alert fires. It searches the catalog, runs read-only queries through Marmot as the person who saved the task, and answers with figures that each link to the query, row and column they came from.',
  },
  {
    q: 'How is a task different from asking an agent over MCP?',
    a: 'An agent connected over MCP answers you, on your laptop, when you ask. A task runs on your instance, so it keeps running when you close the lid, its results are shared with your team next to the data they are about, and it can start on its own when something changes. Both query through the same access checks and land in the same query audit.',
  },
  {
    q: 'Can a task change anything?',
    a: 'Not unless you let it. A task only reads by default. Given tools from a runner you host, such as the Kubernetes plugin, it can propose a change, which waits until enough people approve it and is checked again by the runner before anything happens.',
  },
  {
    q: 'Do I have to move my data?',
    a: 'No. Plugins read metadata from the systems you already run, and queries go to those systems in place. Your data stays where it is.',
  },
  {
    q: 'Is this the same Marmot I can self-host?',
    a: 'It is the same project. Cloud instances run the version we maintain for customers: fixes land there first, and many flow back into the MIT-licensed releases on GitHub. Nothing locks you in, and you can export your catalog and self-host the open source edition at any time.',
  },
  {
    q: 'What data leaves my systems?',
    a: 'Plugins send schemas, ownership, descriptions, lineage and run status. Rows reach your instance only when someone runs a query through a plugin that supports queries, and each query is checked against their roles and recorded in the query audit.',
  },
  {
    q: 'Do I have to give Marmot my database credentials?',
    a: 'No. Register where the secret lives in Google Secret Manager, AWS Secrets Manager, Azure Key Vault or HashiCorp Vault, and your instance reads it when a run starts, over a five-minute OpenID Connect token your cloud trusts. The run record keeps a mask.',
  },
];

/** What people ask about plans and billing, for the pricing page. */
export const pricingFaq: FaqItem[] = [
  {
    q: 'Is there a free plan?',
    a: 'Yes. Creating an account is free and needs no card. Launch your first instance on the Free plan and move to Team or Scale when you outgrow it. A Free instance pauses when it sits idle, and you can start it again from the console. Paid plans are always on.',
  },
  {
    q: 'What is a compute unit?',
    a: 'The capacity your instance runs on. Each unit holds 5,000 assets and comes with the dedicated compute to serve them, with headroom for bursts, so a spike lands on capacity you already have. You need enough units for your catalog or your agent traffic, whichever is bigger. Team holds 1 to 3 units, and Scale 4 or more, at the same $595 per unit.',
  },
  {
    q: 'Why don’t you charge per user?',
    a: 'People browsing a catalog cost almost nothing to serve. What costs compute is the size of your catalog and how hard your agents query it, so that is what units measure, and users are unlimited on every plan.',
  },
  {
    q: 'Can I change units later?',
    a: 'Yes. Add units when the catalog grows or your agents get busier, and remove them when things quieten down. Changes are prorated on the next invoice, and the console shows how much of each unit your instance is using.',
  },
  {
    q: 'What does an Enterprise licence add to open source Marmot?',
    a: 'Open source Marmot has the catalog, lineage, glossary, data products, queries and the MCP server, and grants roles across the whole instance. An Enterprise licence adds what Marmot Cloud has on top: access control per table, data product and glossary term, federated secret stores and workload identity, and a per-agent audit trail with SIEM export. It also comes with help deploying it on your infrastructure, and support with an SLA from a named contact in a shared Slack channel. Pricing is agreed with you.',
  },
  {
    q: 'What does Cloud Enterprise add?',
    a: 'Several instances, a per-agent audit trail with SIEM export, VPC peering and data residency, custom backup retention, plugin development on request and a named support contact with a shared Slack channel. Pricing is agreed with you.',
  },
  {
    q: 'What happens if I cancel?',
    a: 'Your instances keep running until the end of the billing period. After that they are stopped, and you have 30 days to export before they are deleted.',
  },
  {
    q: 'Where does our instance run?',
    a: 'You choose the region when you launch, and your catalog stays there. Every instance runs its own Marmot with its own database, so catalogs are never shared between customers.',
  },
  {
    q: 'Who handles upgrades?',
    a: 'You upgrade Marmot when it suits you, and fixes reach Cloud before the open source releases. Everything underneath is patched continuously, with nothing for you to do.',
  },
  {
    q: 'Who runs Marmot Cloud?',
    a: 'The people who build Marmot. The team includes engineers from HashiCorp, Adidas, Just Eat Takeaway.com and Traefik, who help maintain Kubernetes, Terraform, Redpanda and Cloud Native Computing Foundation projects.',
  },
];

export default function Faq({ items = productFaq }: { items?: FaqItem[] }): JSX.Element {
  useEffect(() => {
    void import("@marmotdata/elements/disclosure.js");
  }, []);
  return (
    <mm-accordion className="mkt-faq">
      {items.map((item) => (
        <mm-disclosure key={item.q} summary={item.q} heading-level="3">
          <p>{item.a}</p>
        </mm-disclosure>
      ))}
    </mm-accordion>
  );
}
