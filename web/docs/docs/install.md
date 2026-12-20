---
title: Install the CLI
description: Install the Marmot CLI on macOS or Linux with Homebrew, a package manager or the install script.
---

import { CliInstall } from '@site/src/components/CliInstall';

# Install the CLI

The `marmot` CLI searches and edits your catalog from the terminal, runs plugins on your own machine and works with Marmot Cloud and any self-hosted instance. The same binary also runs a self-hosted Marmot server.

## Install

<CliInstall />

## Check that it worked

Print the version:

```bash
marmot version
```

## Next steps

- [Sign in and use the CLI](cli.md#authentication) against your instance.
- [Run plugins from the CLI](Populating/CLI.md) to catalog a source from your machine or CI.
- [Run Marmot from the binary](Deploy/CLI.md) to self-host.
