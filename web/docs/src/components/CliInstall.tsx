import React from "react";
import CodeBlock from "@theme/CodeBlock";
import { Steps, Step, Tabs, TabPanel, TipBox } from "./Steps";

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

const APK_FILE = `wget ${RELEASES_URL}/download/v<version>/marmot_<version>_linux_amd64.apk
wget ${RELEASES_URL}/download/v<version>/marmot_<version>_checksums.txt
grep linux_amd64.apk marmot_<version>_checksums.txt | sha256sum -c -
apk add --allow-untrusted ./marmot_<version>_linux_amd64.apk`;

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
 * Shared installation block used by the CLI Reference and Deploy / CLI pages.
 * Update this component to change install instructions everywhere at once.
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
          { label: "Alpine", value: "apk" },
          { label: "Install script", value: "script" },
          { label: "Docker", value: "docker" },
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
            There is no apk repository yet. As root, download the{" "}
            <code>.apk</code> file from{" "}
            <a href={RELEASES_URL} target="_blank" rel="noopener noreferrer">
              GitHub Releases
            </a>{" "}
            and install it. Replace <code>&lt;version&gt;</code> with the
            release number, such as <code>0.16.1</code>, and <code>amd64</code>{" "}
            with <code>arm64</code> on ARM machines. The package is unsigned, so
            check it against the release&apos;s checksum file first:
          </p>
          <CodeBlock language="bash">{APK_FILE}</CodeBlock>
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
          <TipBox variant="info" title="Verify scripts">
            It&apos;s good practice to inspect the contents of any script before
            piping it into a shell.
          </TipBox>
        </TabPanel>

        <TabPanel>
          <p>
            Run the CLI from the Marmot image without installing anything. Mount
            the directory that holds your pipeline file:
          </p>
          <CodeBlock language="bash">{`docker run --rm -v "$PWD:/work" -w /work \\
  ghcr.io/marmotdata/marmot:latest ingest -c pipeline.yaml`}</CodeBlock>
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

export default CliInstall;
