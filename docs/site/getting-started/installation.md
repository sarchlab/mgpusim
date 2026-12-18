---
title: Installation
description: Prepare macOS or Linux for a first MGPUSim experiment.
---

**Your CPU runs both examples.** The repository includes an AMD kernel binary and an NVIDIA instruction trace. You can try them without installing ROCm or CUDA.

You only need an NVIDIA GPU if you want to [record a new CUDA trace](../../nvidia/collection/).

## Install the tools

Use [Go 1.27 or later](https://go.dev/doc/install) for your host CPU and Git. Check them in a terminal.

```sh
go version
git --version
```

For AMD results, install [SQLite Viewer for VS Code](https://marketplace.visualstudio.com/items?itemName=qwtel.sqlite-viewer), [DB Browser for SQLite](https://sqlitebrowser.org/dl/) or the `sqlite3` command line tool. NVIDIA replay prints a summary directly in the terminal.

### Missing Git or SQLite?

- **macOS** — Run `xcode-select --install` for Git. Homebrew users can install the SQLite CLI with `brew install sqlite`.
- **Ubuntu or Debian** — Run `sudo apt update` and `sudo apt install git sqlite3`.
- **Fedora** — Run `sudo dnf install git sqlite`.

## Get the source

```sh
git clone https://github.com/sarchlab/mgpusim.git
cd mgpusim
git rev-parse HEAD
```

Keep the commit ID with your results. If you already have a checkout, start in its root directory. Go downloads dependencies on the first build.

[Run an AMD kernel →](../amd/) · [Replay an NVIDIA trace →](../nvidia/)
