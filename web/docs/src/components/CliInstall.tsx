import React from "react";
import CodeBlock from "@theme/CodeBlock";
import { Steps, Step, Tabs, TabPanel, TipBox } from "./Steps";

const RELEASES_URL = "https://github.com/marmotdata/marmot/releases";
const REPO_URL = "https://dl.cloudsmith.io/public/marmotdata/marmot";

const DEB_REPO = `curl -1sLf '${REPO_URL}/gpg.key' \\
  | sudo gpg --dearmor -o /usr/share/keyrings/marmotdata-marmot-archive-keyring.gpg
curl -1sLf '${REPO_URL}/config.deb.txt?distro=any-distro&codename=any-version' \\
  | sudo tee /etc/apt/sources.list.d/marmotdata-marmot.list
sudo apt-get update`;

const DEB_FILE = `curl -LO ${RELEASES_URL}/download/v<version>/marmot_<version>_linux_amd64.deb
sudo apt install ./marmot_<version>_linux_amd64.deb`;

const RPM_REPO = `sudo curl -1sLf -o /etc/yum.repos.d/marmotdata-marmot.repo \\
  '${REPO_URL}/config.rpm.txt?distro=any-distro&codename=any-version'`;

const RPM_FILE = `curl -LO ${RELEASES_URL}/download/v<version>/marmot_<version>_linux_amd64.rpm
sudo dnf install ./marmot_<version>_linux_amd64.rpm`;

const APK_REPO = `apk add --no-cache bash curl
curl -1sLf '${REPO_URL}/cfg/setup/bash.alpine.sh' \\
  | distro=alpine codename=any-version bash`;

const APK_FILE = `wget ${RELEASES_URL}/download/v<version>/marmot_<version>_linux_amd64.apk
apk add --allow-untrusted ./marmot_<version>_linux_amd64.apk`;

function PackageFile({ ext, code }: { ext: string; code: string }): JSX.Element {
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
          { label: "Automatic", value: "auto" },
          { label: "Arch Linux", value: "arch" },
          { label: "Debian and Ubuntu", value: "deb" },
          { label: "Fedora and RHEL", value: "rpm" },
          { label: "Alpine", value: "apk" },
          { label: "Manual", value: "manual" },
        ]}
      >
        <TabPanel>
          <h4 className="doc-subhead">Homebrew</h4>
          <CodeBlock language="bash">brew install marmot</CodeBlock>

          <h4 className="doc-subhead">Install script</h4>
          <CodeBlock language="bash">curl -fsSL get.marmotdata.io | sh</CodeBlock>

          <TipBox variant="info" title="Verify scripts">
            It&apos;s good practice to inspect the contents of any script before
            piping it into bash.
          </TipBox>
        </TabPanel>

        <TabPanel>
          <p>
            Install the <code>marmotdata-bin</code> package from the AUR with
            your AUR helper, such as yay:
          </p>
          <CodeBlock language="bash">yay -S marmotdata-bin</CodeBlock>
        </TabPanel>

        <TabPanel>
          <Steps>
            <Step title="Add the repository">
              Add the signing key and the apt repository once:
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
              Add the dnf repository once:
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
          <Steps>
            <Step title="Add the repository">
              As root, run the repository&apos;s setup script once. It adds the
              signing key and the apk repository:
              <CodeBlock language="bash">{APK_REPO}</CodeBlock>
            </Step>
            <Step title="Install marmot">
              <CodeBlock language="bash">apk add marmot</CodeBlock>
            </Step>
          </Steps>
          <PackageFile ext="apk" code={APK_FILE} />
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
              <CodeBlock language="bash">sudo mv marmot /usr/local/bin/</CodeBlock>
            </Step>
          </Steps>
        </TabPanel>
      </Tabs>
      <p>
        The packages install the binary as <code>/usr/bin/marmot</code> and link{" "}
        <code>docker-credential-marmot</code> to it. The apt, dnf and apk
        repositories are hosted for free by{" "}
        <a href="https://cloudsmith.com" target="_blank" rel="noopener noreferrer">
          Cloudsmith
        </a>
        .
      </p>
    </>
  );
}

export default CliInstall;
