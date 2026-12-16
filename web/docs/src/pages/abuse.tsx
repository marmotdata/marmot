import React, { useEffect } from "react";
import Layout from "@theme/Layout";
import Link from "@docusaurus/Link";
import styles from "./security.module.css";

const ABUSE_EMAIL = "abuse@marmotdata.io";

// Where to report a Marmot Cloud instance being misused. Linked from
// marmotdata.cloud itself and from its security.txt, as the Public Suffix List
// asks of a domain that hosts many customers' sites.
export default function Abuse(): JSX.Element {
  useEffect(() => {
    void import("@marmotdata/elements/topography.js");
  }, []);
  return (
    <Layout
      title="Report abuse"
      description="How to report a Marmot Cloud instance used for phishing, malware, spam or other harm."
    >
      <div className="mkt-site">
        <header className={styles.head}>
          <mm-topography seed="31" density="sparse" fade="start"></mm-topography>
          <div className="mm-container">
            <div className={styles.headText}>
              <h1 className={`mkt-doc__title ${styles.title}`}>Report abuse on Marmot Cloud</h1>
              <p className="mkt-doc__lede">
                Every Marmot Cloud instance runs at its own address under marmotdata.cloud, and each one belongs to one
                of our customers. If one is being used for phishing, malware, spam or anything else that harms people,
                tell us and we will look into it.
              </p>
              <div className={styles.actions}>
                <a className="mm-btn mm-btn--primary" href={`mailto:${ABUSE_EMAIL}`}>
                  Email {ABUSE_EMAIL}
                </a>
              </div>
            </div>
          </div>
        </header>

        <div className={`mkt-doc ${styles.doc}`}>
          <div className="mm-container">
            <article className="mkt-doc__body">
              <h2 id="what-to-send">What to send</h2>
              <p>
                Email <a href={`mailto:${ABUSE_EMAIL}`}>{ABUSE_EMAIL}</a> with:
              </p>
              <ul>
                <li>The full address of the instance, for example acme.marmotdata.cloud</li>
                <li>What you saw and when, with the time zone</li>
                <li>Screenshots, or the message you received with its full headers if it came by email</li>
              </ul>

              <h2 id="what-happens">What happens next</h2>
              <p>
                We look into the instance and can suspend it while we investigate. We reply to let you know we have
                your report, and we may ask you for more detail.
              </p>

              <h2 id="other">Something else?</h2>
              <p>
                To report a vulnerability in Marmot itself, see our <Link to="/security">security policy</Link>.
              </p>
            </article>
          </div>
        </div>
      </div>
    </Layout>
  );
}
