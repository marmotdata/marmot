import React from "react";
import CodeBlock from "@theme/CodeBlock";
import Link from "@docusaurus/Link";
import { useDocsVersionCandidates } from "@docusaurus/plugin-content-docs/client";
import { Steps, Step, Tabs, TabPanel } from "./Steps";

const RELEASES_URL = "https://github.com/marmotdata/marmot/releases";
const REPO_URL = "https://packages.marmotdata.io";

const DEB_REPO = `sudo curl -fsSL -o /usr/share/keyrings/marmot.gpg ${REPO_URL}/marmot.gpg
echo "deb [signed-by=/usr/share/keyrings/marmot.gpg] ${REPO_URL}/deb stable main" \\
  | sudo tee /etc/apt/sources.list.d/marmot.list
sudo apt-get update`;

const DEB_FILE = `curl -LO ${RELEASES_URL}/download/v<version>/marmot_<version>_linux_amd64.deb
sudo apt install ./marmot_<version>_linux_amd64.deb`;

const RPM_REPO = `sudo curl -fsSL -o /etc/yum.repos.d/marmot.repo ${REPO_URL}/rpm/marmot.repo`;

const RPM_FILE = `curl -LO ${RELEASES_URL}/download/v<version>/marmot_<version>_linux_amd64.rpm
sudo dnf install ./marmot_<version>_linux_amd64.rpm`;

function PackageFile({
  ext,
  code,
}: {
  ext: string;
  code: string;
}): JSX.Element {
  return (
    <>
      <h4 className="doc-subhead">Install a package file</h4>
      <p>
        Without the repository, download the <code>.{ext}</code> file from{" "}
        <a href={RELEASES_URL} target="_blank" rel="noopener noreferrer">
          GitHub Releases
        </a>{" "}
        and install it. Replace <code>&lt;version&gt;</code> with the release
        number, such as <code>0.16.1</code>, and <code>amd64</code> with{" "}
        <code>arm64</code> on ARM machines:
      </p>
      <CodeBlock language="bash">{code}</CodeBlock>
    </>
  );
}

/**
 * Every way to install the CLI. Only the Install the CLI page renders it; other pages use CliInstallStep so the methods live in one place.
 */
export function CliInstall(): JSX.Element {
  return (
    <>
      <Tabs
        items={[
          { label: "macOS", value: "macos" },
          { label: "Arch Linux", value: "arch" },
          { label: "Debian and Ubuntu", value: "deb" },
          { label: "Fedora and RHEL", value: "rpm" },
          { label: "Install script", value: "script" },
          { label: "Manual", value: "manual" },
        ]}
      >
        <TabPanel>
          <p>
            Install Marmot with{" "}
            <a href="https://brew.sh" target="_blank" rel="noopener noreferrer">
              Homebrew
            </a>
            . The same command works with Homebrew on Linux:
          </p>
          <CodeBlock language="bash">brew install marmot</CodeBlock>
          <p>
            Update it with <code>brew upgrade marmot</code>.
          </p>
        </TabPanel>

        <TabPanel>
          <p>
            Install the <code>marmot-bin</code> package from the AUR with your
            AUR helper, such as yay:
          </p>
          <CodeBlock language="bash">yay -S marmot-bin</CodeBlock>
        </TabPanel>

        <TabPanel>
          <Steps>
            <Step title="Add the repository">
              Add the signing key and the apt repository once. The one
              repository serves every Debian and Ubuntu release:
              <CodeBlock language="bash">{DEB_REPO}</CodeBlock>
            </Step>
            <Step title="Install marmot">
              <CodeBlock language="bash">sudo apt-get install marmot</CodeBlock>
            </Step>
          </Steps>
          <PackageFile ext="deb" code={DEB_FILE} />
        </TabPanel>

        <TabPanel>
          <Steps>
            <Step title="Add the repository">
              Add the dnf repository once. It checks the signatures of both the
              repository and each package:
              <CodeBlock language="bash">{RPM_REPO}</CodeBlock>
            </Step>
            <Step title="Install marmot">
              dnf asks you to accept the repository&apos;s signing key the first
              time:
              <CodeBlock language="bash">sudo dnf install marmot</CodeBlock>
            </Step>
          </Steps>
          <PackageFile ext="rpm" code={RPM_FILE} />
        </TabPanel>

        <TabPanel>
          <p>
            On macOS or Linux, the install script downloads the right binary for
            your machine, checks it against the release&apos;s checksums and
            puts it on your <code>PATH</code>:
          </p>
          <CodeBlock language="bash">
            curl -fsSL get.marmotdata.io | sh
          </CodeBlock>
          <p>
            To read the script before it runs, save it first with{" "}
            <code>curl -fsSL get.marmotdata.io -o install.sh</code>, then run{" "}
            <code>sh install.sh</code>.
          </p>{" "}
        </TabPanel>

        <TabPanel>
          <Steps>
            <Step title="Download the binary">
              Download the latest Marmot binary for your platform from{" "}
              <a href={RELEASES_URL} target="_blank" rel="noopener noreferrer">
                GitHub Releases
              </a>
              .
            </Step>
            <Step title="Make it executable">
              <CodeBlock language="bash">chmod +x marmot</CodeBlock>
            </Step>
            <Step title="Move to your PATH">
              <CodeBlock language="bash">
                sudo mv marmot /usr/local/bin/
              </CodeBlock>
            </Step>
          </Steps>
        </TabPanel>
      </Tabs>
      <p>
        The packages install the binary as <code>/usr/bin/marmot</code> and link{" "}
        <code>docker-credential-marmot</code> to it.
      </p>
    </>
  );
}

/**
 * The short form for pages where installing the CLI is one step of a larger task: the install script and a link to every other method.
 */
export function CliInstallStep(): JSX.Element {
  // The page's path differs between released and unreleased docs, so look it up in the reader's version.
  const installPath = useDocsVersionCandidates("default")
    .flatMap((version) => version.docs)
    .find((doc) => doc.id === "install")?.path;
  return (
    <>
      <p>Install the Marmot CLI on macOS or Linux:</p>
      <CodeBlock language="bash">curl -fsSL get.marmotdata.io | sh</CodeBlock>
      <p>
        To install it with Homebrew, apt, dnf or the AUR instead, see{" "}
        <Link to={installPath ?? "/docs/install"}>Install the CLI</Link>.
      </p>
    </>
  );
}

export default CliInstall;
