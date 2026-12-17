---
title: Installation
description: Prepare macOS or Linux for a first MGPUSim experiment.
---

**No GPU or ROCm installation is required for these tutorials.** The FIR and Vector Add samples include compiled AMD kernels. Your CPU runs the simulator.

You will build a simulator, verify a filter, compare two input sizes and then change how two simulated GPUs share work.

## Install the tools

Use **Go 1.27 or later**, Git and a C compiler. For results, choose [SQLite Viewer for VS Code](https://marketplace.visualstudio.com/items?itemName=qwtel.sqlite-viewer), [DB Browser for SQLite](https://sqlitebrowser.org/dl/) or the `sqlite3` command line tool. The final [workgroup experiment](../workgroup-scheduling/) also uses Python 3.

### macOS

Install the Xcode Command Line Tools for Git and Clang if you don't already have them.

```sh
xcode-select --install
```

Install Go using the [macOS installer](https://go.dev/doc/install). Open a new terminal after installation. If you use Homebrew, you can instead run `brew install go`. Use `brew install sqlite python` if those tools are missing.

### Linux

On Ubuntu or Debian, install the build tools and utilities with:

```sh
sudo apt update
sudo apt install build-essential git sqlite3 python3
```

On Fedora, use:

```sh
sudo dnf install gcc git sqlite python3
```

Follow the [Go installation instructions for Linux](https://go.dev/doc/install) if your installed version is older than 1.27. Choose the download for your **host CPU** (for example, ARM64 or AMD64).

## Check your environment

```sh
go version
go env CGO_ENABLED
cc --version
git --version
sqlite3 --version
python3 --version
```

Skip the `sqlite3` check if you chose a graphical viewer. Check that Go reports at least 1.27 and that `CGO_ENABLED` prints `1`. If it prints `0`, check that the C compiler is on your path and run `export CGO_ENABLED=1` in the same shell.

## Get the source

```sh
git clone https://github.com/sarchlab/mgpusim.git
cd mgpusim
git rev-parse HEAD
```

Keep the commit ID with your results. If you already have a checkout, start in its root directory. Go downloads dependencies on the first build.

[Next: Run your first GPU simulation →](../getting-started/)
