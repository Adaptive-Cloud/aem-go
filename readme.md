# Adaptive Environment Manager (AEM)

Adaptive Environment Manager (AEM) is a tool designed to simplify and automate the management of development environment dependencies such as Node.js, Java, and Android SDK components.

AEM is especially useful for developers working with frameworks such as React Native, where managing multiple versions of development tools across projects can become cumbersome and time-consuming.

By automating environment setup and version management, AEM enables developers to spend less time configuring development environments and more time building software.

[AEM Demo](https://github.com/user-attachments/assets/216dd516-6744-480b-aecd-a063334166c1)

## Table of Contents

* [Overview](#overview)
* [Features](#features)
* [Supported Packages](#supported-packages)
* [Installation](#installation)
* [Usage](#usage)
* [Project Configuration](#project-configuration)
* [Android Configuration](#android-configuration)
* [Setup Hooks](#setup-hooks)
* [Environment Setup](#environment-setup)
* [Shell Environment Integration](#shell-environment-integration)
* [Providers, Cache, and Upgrades](#providers-cache-and-upgrades)
* [Troubleshooting](#troubleshooting)
* [Releases](#releases)
* [Contribution](#contribution)
* [Motivation](#motivation)
* [Future Plans](#future-plans)
* [Contact](#contact)

## Overview

Modern development environments often require multiple versions of Node.js, Java JDK, Android SDK platforms, Android NDK, Build Tools, and other development dependencies.

Different projects may require different versions of these tools. Manually installing, configuring, and switching between them can be error-prone and time-consuming.

AEM provides a centralized way to install, manage, and switch between development environment dependencies.

AEM can:

* Install and manage multiple Node.js versions.
* Download and manage Java JDK versions.
* Install and manage Android SDK components.
* Manage Android NDK versions.
* Manage Android Build Tools versions.
* Manage CMake versions.
* Configure project-specific development environments.
* Automatically install missing dependencies from `aem.json`.
* Switch active tool versions.
* Provide a consistent environment across macOS, Linux, and Windows.

Although React Native is one of the primary use cases, **AEM itself is framework-agnostic**.

AEM does not determine which versions a framework requires. Instead, the developer explicitly defines the required environment in the project's `aem.json`.

## Features

### Node.js Version Management

Install, list, switch, and manage multiple Node.js versions.

```bash
aem install node 20
aem use node 20.11.1
aem list node
```

### Java JDK Management

Download and install Java JDK distributions and manage multiple JDK versions.

```bash
aem install java 17
aem use java 17.0.15
aem list java
```

AEM currently supports downloading JDKs through the Azul Zulu API.

### Android SDK Management

AEM can automate Android development environment setup, including:

* Android SDK platforms
* Android Build Tools
* Android NDK
* CMake
* Android system images
* Android SDK command-line tools
* Android Platform Tools

Install an individual Android component by its raw `sdkmanager` package ID;
AEM handles the command-line tools, license acceptance, and installation:

```bash
aem install android "platforms;android-37.1"
```

Quote package IDs containing `;` so the shell passes them to AEM as one
argument. The semicolon is interpreted by shells as a command separator.

### Project-Aware Setup

Projects can define their required environment in an `aem.json` file.

Running:

```bash
aem setup
```

automatically installs and activates the dependencies declared by the project.

### Project Initialization

Create a project-specific canonical `aem.json`:

```bash
aem init
```

`aem init` opens a terminal menu that scans AEM-managed and `PATH`-available
Node.js and Java runtimes, plus configurable packages from the local Android
SDK. Choose one runtime version with the arrow keys, and use Space to toggle
Android platforms, Build Tools, NDKs, CMake versions, and system images. Android
components start unchecked, so select only what the project requires.
Use `aem init --force` only when you deliberately want to replace an existing
configuration.

### Cross-Platform

AEM is designed to support:

* Windows
* macOS
* Linux

### Lightweight and Fast

AEM is written in Go, providing a lightweight CLI with minimal runtime dependencies.

### Extensible

AEM uses a provider-based architecture so additional runtimes and development tools can be added in the future.

## Supported Packages

### Node.js

Manage multiple Node.js distributions and versions.

```bash
aem install node 20
aem list node
aem use node 20.11.1
aem available node
aem uninstall node 20.11.1
```

### Java JDK

Manage multiple JDK versions.

```bash
aem install java 17
aem list java
aem use java 17.0.15
```

JDK downloads are currently provided through the Azul Zulu API.

### Android

AEM installs and reports these managed Android SDK components:

* SDK platforms
* Build Tools
* NDK
* CMake
* System images

Remove an individual Android component by its raw `sdkmanager` package ID.
The command-line tools remain installed because AEM uses them to manage other
components:

```bash
aem uninstall android "platforms;android-37.1"
```
* Platform Tools
* Command-line Tools

## Installation

### Prerequisites

* Internet connection for downloading SDKs and runtimes

### Install

```bash
curl -fsSL https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/refs/heads/main/scripts/install.sh | bash
```

On macOS and Linux, the installer downloads the matching released `aem` binary,
verifies the release signature and the published checksum, installs it to
`$AEM_HOME/bin/aem` (default: `~/.aem/bin/aem`), and updates the detected Bash
or Zsh profile. Open a new terminal after it completes. The signature is
checked with OpenSSL 3 when available and otherwise with `bc` (present on
macOS and most Linux systems); if neither exists the installer refuses to
continue. See [Verifying Releases](#verifying-releases).

On Windows, run this in PowerShell:

```powershell
irm https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/refs/heads/main/scripts/install.ps1 | iex
```

The Windows installer downloads the matching released binary, verifies the
release signature and its SHA-256 checksum, then sets persistent per-user
environment variables; open a new terminal afterwards.

The macOS/Linux installer retains an existing `ANDROID_HOME`; if it is not
set, it asks for an existing Android SDK directory and configures
`ANDROID_HOME` and `ANDROID_SDK_ROOT` to that location, and adds the SDK's
`platform-tools` and command-line-tools directories to `PATH`. Android
integration is optional: leave the prompt empty, pass `--no-android`, or run
without a terminal to skip it. Pass `--android-home PATH` to configure it
non-interactively; a path that does not exist is an error. Use
`--aem-home PATH` on macOS/Linux or `-AemHome PATH` on Windows to use another
AEM directory. By default, both installers use the latest release. Pass
`--version 1.2.3` on macOS/Linux or `-Version 1.2.3` on Windows to install a
specific release.

### Uninstall

The uninstallers remove the AEM executable and the environment integration but
retain installed runtimes and SDKs by default:

```bash
./scripts/uninstall.sh
```

```powershell
.\scripts\uninstall.ps1
```

Pass `--remove-data` (macOS/Linux) or `-RemoveData` (Windows) to also delete
the selected `AEM_HOME` directory and every AEM-managed runtime and SDK. As a
safety check, it refuses to delete `/`, your home directory or one of its
parents, or a directory that does not look like an AEM home (one containing
`sys_installed/` or the installer's `env.sh` or state), and stops before
changing anything.

### Release Archives

Tagged releases publish standalone archives for Linux, macOS, and Windows
(AMD64 and ARM64 where supported). Download the archive matching your machine
from the [GitHub Releases page](https://github.com/Adaptive-Cloud/aem-go/releases),
then verify it as described in [Verifying Releases](#verifying-releases) before
adding the extracted directory to your `PATH`. Use `aem version` to see the installed build version,
commit, and build date.

### Build from Source

From a local AEM checkout, build and install the executable without downloading
a release from source control. It installs AEM in `AEM_HOME/bin` and configures
the same environment integration as the release installer:

```bash
./scripts/build.sh --android-home /path/to/Android/sdk
```

Source builds bundle a version derived from `git describe` (the nearest tag),
the commit, and the build date, so `aem version` identifies the exact checkout
the executable came from. Commits past the tag and local changes are recorded
as build metadata, for example `1.0.5+3.g65cbfc0.dirty`; a checkout without
tags reports `dev+g65cbfc0`.

Pass `--aem-home PATH`, `--profile PATH`, or `--no-profile` as needed:

```bash
./scripts/build.sh --aem-home "$HOME/.aem-dev" --no-profile --android-home /path/to/Android/sdk
```

On Windows, run the PowerShell equivalent:

```powershell
.\scripts\build.ps1
```

It installs `aem.exe` in `AEM_HOME\bin` and configures the same persistent
user environment variables as `install.ps1`. Pass `-AemHome PATH` to choose a
different AEM home:

```powershell
.\scripts\build.ps1 -AemHome C:\Users\you\.aem-dev
```

## Usage

Run:

```bash
aem --help
```

to see available commands.

### Initialize a Project

Create an `aem.json` template:

```bash
aem init
```

The command opens a keyboard-driven terminal UI. Use ↑/↓ (or `j`/`k`) to move,
Enter to select a Node.js or Java version, and Space to toggle detected Android
SDK components before confirming them with Enter. It then prints the path it
created. If you skip every option, the initial contents are valid and
intentionally minimal:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {},
  "android": {},
  "hooks": {}
}
```

The generated configuration can then be reviewed and committed to source control.

`aem init` only creates the project configuration. It does not install the dependencies.
For automation, use `aem init --non-interactive` to create the minimal template
without prompts.

Use:

```bash
aem setup
```

to install and configure the environment defined by the generated `aem.json`.

### List Available Versions

```bash
aem available node
aem available java
aem available node 20     # only 20.x releases
```

`available` prints the newest 10 matching versions, one per line on stdout.
When more versions match, a note such as
`(showing 10 of 312; pass a version prefix to narrow)` is written to stderr so
the list stays easy to parse. A prefix matches whole version components, so
`20` matches 20.x but not 200.x. When nothing matches, `available` reports an
error and exits with a non-zero status. Android packages are not listed here;
use `sdkmanager --list` to discover Android SDK package IDs.

### Install a Runtime

```bash
aem install node 20
aem install java 17
```

### Switch the Active Runtime

```bash
aem use node 20.11.1
aem use java 17.0.15
aem use node 20           # the newest installed 20.x
```

`use` matches the argument against installed versions on whole version
components and selects the newest match, then prints the version it
activated (for example `Using node 20.19.4`). It fails when no installed
version matches; run `aem install` first.

### Show Installed Versions

```bash
aem list node
aem list java
aem list android
```

### Remove an Inactive Runtime

```bash
aem uninstall node 20.11.1
aem uninstall java 17.0.15
aem uninstall android "platforms;android-37.1"
```

A runtime argument may be an exact version or a prefix such as `20`, matched
on version-component boundaries. Unlike `aem use`, a prefix must match exactly
one installed version: when several match (for example `20` with 20.9.0 and
20.19.4 installed), nothing is removed and AEM lists the candidates so you can
pass the exact version. AEM prints the version it removed and fails, with exit
status 3, when nothing installed matches or the prefix is ambiguous. For safety, AEM refuses to remove a runtime selected through
`aem use` or `aem setup`. Switch to another version first.

### Show Currently Active Runtimes

```bash
aem current
```

`current` and `doctor` read the same links that `use` and `setup` write, so
they honor `AEM_NODE_SYMLINK` and `AEM_JAVA_SYMLINK`.

### Inspect Local Environment

```bash
aem doctor
```

### Update AEM

AEM keeps the version from the build tag bundled in the executable; check it
with `aem version`. To upgrade the executable itself in place:

```bash
aem update --check   # report whether a newer release exists
aem update           # download, verify, and install the newest release
aem update --version 1.2.3   # switch to a specific release
```

The update targets the release assets published on the project's GitHub
Releases page for the detected operating system and architecture. It first
checks the Ed25519 signature `checksums.txt.sig` on the release's
`checksums.txt` against the release key built into `aem`, then downloads the
archive, verifies its SHA-256 checksum, and swaps the running executable. A
release with a missing or invalid signature is refused (exit status `3`)
before the archive is downloaded. The previous executable is restored
automatically if the swap fails. Reinstall the same version, downgrade, or
replace a development build by adding `--force`.

Releases published before release signing have no `checksums.txt.sig`. To
install one of those anyway, run `AEM_ALLOW_UNSIGNED_UPDATE=1 aem update ...`;
AEM then prints a warning and relies on the checksum alone. The variable only
accepts the value `1`, and it never overrides a signature that is present but
invalid.

### Set Up the Current Project

```bash
aem setup
```

AEM searches for the nearest `aem.json` in the current directory or one of its parent directories.

If a requested dependency is missing, AEM downloads and installs it automatically.

### Command Summary

| Command         | Description                                                 |
| --------------- | ----------------------------------------------------------- |
| `aem init`      | Interactively create and validate a canonical `aem.json`    |
| `aem setup`     | Install and configure the environment defined by `aem.json` |
| `aem install`   | Install a Node/Java version or raw Android SDK package ID   |
| `aem list`      | List installed versions                                     |
| `aem use`       | Switch the active version                                   |
| `aem available` | List available remote versions                              |
| `aem uninstall` | Remove an inactive runtime or Android SDK package           |
| `aem current`   | Show currently active runtimes                              |
| `aem doctor`    | Inspect local AEM environment                               |
| `aem update`    | Self-update the aem executable to the newest release        |

> Commands and flags may evolve during development. Run `aem --help` for the latest usage information.

### Errors and Exit Status

Command output goes to stdout. When a command fails, AEM prints one
`aem: <message>` line to stderr; usage text is shown only on request
(`aem <command> --help`). The exit status is:

| Status | Meaning |
| --- | --- |
| `0` | Success |
| `1` | The command failed for another reason (for example a filesystem error or an invalid `aem.json`) |
| `2` | The command line was invalid (wrong number of arguments, unknown flag or command) |
| `3` | The requested version or package was rejected: invalid, not available, not installed, or an ambiguous prefix. Retrying will not help |
| `4` | A download or remote metadata request failed (network error, HTTP error, or a download that failed verification). Retrying may help |
| `130` | The command was interrupted (Ctrl-C or SIGTERM) |

### Running AEM Concurrently

Several `aem` processes can share one `AEM_HOME` or Android SDK (two
terminals, an IDE task next to a shell, parallel CI steps). AEM serializes the
commands that change shared state instead of letting them race:

* `install`, `use`, and `uninstall` take a lock per runtime, so Node.js and
  Java operations run one at a time per runtime but never block each other.
  `aem setup` takes each runtime's lock in turn.
* Android SDK operations (`install`, `uninstall`, and the Android part of
  `setup`, including the command-line tools bootstrap) take a lock per SDK.
* `aem update` takes a lock while it downloads, verifies, and replaces the
  executable.

Read-only commands (`list`, `current`, `available`, `doctor`, `update
--check`) never wait. While a command waits it prints, for example:

```text
Waiting for another aem process to finish with node (lock: /home/me/.aem/locks/node.lock)
```

It continues on its own once the other process finishes, and re-checks what is
installed first, so a version the other process just installed is reused
instead of downloaded again. Press Ctrl-C to stop waiting (exit status `130`).

The lock files are:

| Lock | Protects |
| --- | --- |
| `$AEM_HOME/locks/node.lock` | Node.js install, use, and uninstall |
| `$AEM_HOME/locks/java.lock` | Java install, use, and uninstall |
| `$AEM_HOME/locks/selfupdate.lock` | `aem update` |
| `.aem.update.lock` (`.aem.exe.update.lock` on Windows) next to the executable | Replacing that executable during `aem update` |
| `<ANDROID_HOME>/.aem-sdk.lock` | Android SDK operations on that SDK |
| `<ANDROID_HOME>/cmdline-tools/.aem-install.lock` | Android command-line tools bootstrap |

The Android locks live in the SDK, so every AEM using that SDK honors them
whatever its `AEM_HOME`; likewise the executable lock serializes updates of
one binary run with different `AEM_HOME`s. Android commands with nothing to do
(every requested package already installed) take no lock, so a preinstalled
SDK you cannot write to still works. Lock files are created with mode `0666`
less your umask, so members of a group sharing an SDK can all use them, and a
lock file you can only read is still locked through a read-only handle. A lock is held through an open file, so the operating
system releases it when the process exits, even if it crashes or is killed;
there are no stale locks to clean up. The files themselves stay on disk; do not
delete them while AEM may be running.

## Project Configuration

A project can define its development environment using an `aem.json` file.

The configuration is **declarative**:

> The developer defines what versions the project needs. AEM determines how to install and configure them.

AEM does not attempt to determine the React Native version or infer dependency versions from the framework.

### Example

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {
    "node": "20.19.4",
    "java": "17"
  },
  "android": {
    "platforms": [
      "35"
    ],
    "buildTools": [
      "35.0.0"
    ],
    "ndk": [
      "27.0.12077973"
    ],
    "cmake": [
      "3.22.1"
    ],
    "systemImages": [
      {
        "apiLevel": 35,
        "variant": "google_apis",
        "architecture": "arm64-v8a"
      }
    ]
  },
  "hooks": {
    "preSetup": [],
    "postSetup": []
  }
}
```

The `aem.json` file should normally be committed to source control so that the project's environment requirements can be reproduced by other developers and CI systems.

`$schema` points editors and JSON tooling to the AEM schema. `runtime`,
`android`, and `hooks` are optional, so a project can declare only the pieces
it needs.

AEM validates `aem.json` like the schema does: an unknown or misspelled key at
any level (for example `"nodejs"` or `"buildtools"`) is an error rather than
being ignored, and key names are case-sensitive. `runtime.node` and
`runtime.java` must be non-empty strings; omit a key to skip that runtime.
Runtime versions are numeric, optionally prefixed with `v`: a full version
(`20.19.4`) or a prefix (`20`, `17.0`). `runtime.java` also accepts the legacy
`1.8` and `1.8.0_392` forms. Ranges and aliases such as `^20`, `>=18` or `lts`
are rejected when `aem.json` is loaded, before any hook runs.

### Migrating Legacy Configuration

Older configuration files used top-level `node` and `jdk`, plus Android
`sdk` and `build-tool`. AEM continues to read those fields and reports a
migration notice during setup, but new configurations must use the canonical
shape:

| Legacy field | Canonical field |
| --- | --- |
| `node` | `runtime.node` |
| `jdk` | `runtime.java` |
| `android.sdk` | `android.platforms` |
| `android.build-tool` | `android.buildTools` |

Do not mix legacy and canonical names in the same configuration; that is
rejected to avoid ambiguous setup results.

### Optional Components

Projects do not need to define every available dependency.

For example, a project may only require Node.js:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {
    "node": "20.19.4"
  }
}
```

Or Node.js and Java:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {
    "node": "20.19.4",
    "java": "17"
  }
}
```

Android components can be added when required:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {
    "node": "20.19.4",
    "java": "17"
  },
  "android": {
    "platforms": [
      "35"
    ],
    "buildTools": [
      "35.0.0"
    ],
    "ndk": [
      "27.0.12077973"
    ]
  }
}
```

AEM should only configure the components explicitly declared by the developer, along with any underlying prerequisites required to install them.

## Android Configuration

Android components are defined using human-readable configuration rather than raw Android `sdkmanager` package identifiers.

### SDK Platforms

Specify Android API levels:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "android": {
    "platforms": [
      "34",
      "35"
    ]
  }
}
```

AEM translates:

```text
"34"
```

into the Android package:

```text
platforms;android-34
```

### Android Build Tools

Specify Build Tools versions:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "android": {
    "buildTools": [
      "34.0.0",
      "35.0.0"
    ]
  }
}
```

AEM translates:

```text
"34.0.0"
```

into:

```text
build-tools;34.0.0
```

### Android NDK

Specify NDK versions:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "android": {
    "ndk": [
      "25.1.8937393",
      "27.0.12077973"
    ]
  }
}
```

AEM translates:

```text
"25.1.8937393"
```

into:

```text
ndk;25.1.8937393
```

### CMake

Specify CMake versions:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "android": {
    "cmake": [
      "3.22.1"
    ]
  }
}
```

AEM translates:

```text
"3.22.1"
```

into:

```text
cmake;3.22.1
```

### Android System Images

System images use structured configuration because the Android package identifier contains multiple pieces of information.

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "android": {
    "systemImages": [
      {
        "apiLevel": 34,
        "variant": "google_apis",
        "architecture": "arm64-v8a"
      }
    ]
  }
}
```

AEM translates this configuration into:

```text
system-images;android-34;google_apis;arm64-v8a
```

The configuration fields are:

| Field          | Description                                 |
| -------------- | ------------------------------------------- |
| `apiLevel`     | Android API level                           |
| `variant`      | System image variant, such as `google_apis` |
| `architecture` | System image CPU architecture               |
| `package`      | Optional exact SDK package ID for preview versions, such as `android-37.0` |

The raw `sdkmanager` identifier is normally an implementation detail of the Android provider. `aem init` adds `package` only when an Android preview image needs an exact identifier, such as `system-images;android-37.0;...`.

### Android Command-Line Tools

AEM automatically ensures that the Android command-line tooling required to perform SDK setup is available.

This may include:

* Android SDK Command-line Tools
* `sdkmanager`
* Android Platform Tools

These are considered infrastructure required by the Android provider rather than project-specific dependencies that developers need to declare in every `aem.json`.

During setup, AEM uses the Android SDK command-line tooling to install the requested Android components.
When any Android component is requested, AEM also installs `platform-tools` as
the shared SDK prerequisite. Re-running setup only passes locally missing
components to `sdkmanager`; it does not use the Android repository to resolve
or validate already installed local package directories.

### Inspecting Android Components

Use the same list command used for runtimes to see locally installed Android
package identifiers:

```bash
aem list android
```

`aem list android` reads the SDK selected through `ANDROID_HOME` (or
`ANDROID_SDK_ROOT`) and prints every locally installed package. It reads Android
package metadata, so packages installed outside AEM—such as emulator, sources,
and extras—are included as well.
`aem doctor` includes that SDK path, an installed-component count, and the
component inventory. Android is not an active runtime, so it is intentionally
absent from `aem current`.

## Setup Hooks

The optional `hooks` object defines lifecycle hooks around `aem setup`:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "hooks": {
    "preSetup": [],
    "postSetup": []
  }
}
```

`preSetup` runs before dependency installation and activation; `postSetup` runs
after setup completes. Both fields are ordered arrays of shell commands that
run from the directory containing `aem.json`. A failed hook stops setup and is
reported as an error. Leave a field as an empty array when no hook is required.

`preSetup` hooks inherit the caller's environment. `postSetup` hooks run with
the environment setup just produced, even when shell integration is not
loaded (for example in CI): the active Node.js and JDK `bin` directories come
first on `PATH`, `JAVA_HOME` points at the active JDK, and `ANDROID_HOME` and
`ANDROID_SDK_ROOT` name the SDK setup used when `android` is configured.

Hooks run through `sh -c` on macOS and Linux and through `cmd /S /C` on
Windows. On Windows the hook text is passed to `cmd.exe` unchanged, so quoted
paths such as `"C:\Program Files\tool\run.cmd" --flag` work as typed.

## Environment Setup

When running:

```bash
aem setup
```

AEM:

1. Searches for the nearest `aem.json`.
2. Loads and validates the configuration.
3. Detects the host operating system.
4. Detects the host architecture.
5. Checks existing runtime installations and the configured Android SDK.
6. Installs missing runtimes.
7. Installs missing Android components.
8. Activates the requested runtime versions.
9. Configures the environment.
10. Reports the resulting environment.

The setup operation should be idempotent.

Running:

```bash
aem setup
```

multiple times should not reinstall components that are already correctly installed.

### AEM Home

AEM stores managed Node.js and Java runtimes inside a dedicated directory.
Android packages are installed in the SDK selected through `ANDROID_HOME`.

If `AEM_HOME` is not configured, the default location is:

**macOS / Linux**

```text
~/.aem
```

**Windows**

```text
%USERPROFILE%\.aem
```

AEM-managed installations may be organized approximately as:

```text
~/.aem/
├── bin/
│   └── aem
├── current/
│   ├── node
│   └── java
├── locks/
│   ├── node.lock
│   ├── java.lock
│   └── selfupdate.lock
├── sys_installed/
│   ├── node/
│   └── java/
├── tmp/
└── versions.json (legacy activation state, when present)
```

The exact internal structure may change as the project evolves.

### Active Versions

AEM uses stable paths for active versions.

For example:

```text
~/.aem/current/node
~/.aem/current/java
```

These paths point to the currently selected versions.

This allows the user's shell configuration to remain stable even when the active version changes.

For example:

```text
~/.aem/current/node
        ↓
~/.aem/versions/node/20.11.1
```

After switching versions:

```text
~/.aem/current/node
        ↓
~/.aem/versions/node/22.14.0
```

### Environment Variables

The platform installers above configure these values automatically. For a
manual setup, add the following to your shell profile:

```bash
export AEM_HOME="${AEM_HOME:-$HOME/.aem}"
export JAVA_HOME="$AEM_HOME/current/java"
if [ "$(uname -s)" = "Darwin" ]; then
  export JAVA_HOME="$JAVA_HOME/Contents/Home"
fi
export ANDROID_HOME="/path/to/your/Android/sdk"
export ANDROID_SDK_ROOT="$ANDROID_HOME"
export PATH="$AEM_HOME/bin:$AEM_HOME/current/node/bin:$JAVA_HOME/bin:$ANDROID_HOME/platform-tools:$ANDROID_HOME/cmdline-tools/latest/bin:$PATH"
```

The macOS/Linux installer adds a clearly marked, removable block to the chosen
shell profile; `scripts/uninstall.sh` removes only that block. The Windows
installer changes only per-user environment variables and records their prior
values so `scripts/uninstall.ps1` can restore them.

## Shell Environment Integration

`aem use` and `aem setup` change stable links below `$AEM_HOME/current`; they
do not modify a terminal that is already open. Configure the shell once to use
those stable paths, then opening a new shell (or sourcing its configuration)
picks up every subsequent runtime switch.

On macOS and Linux, `./scripts/install.sh` writes `$AEM_HOME/env.sh` and adds a
marked source block to the selected Bash or Zsh profile. It exports:

```text
PATH=$AEM_HOME/bin:$AEM_HOME/current/node/bin:$JAVA_HOME/bin:...
JAVA_HOME=$AEM_HOME/current/java
ANDROID_HOME=<your existing Android SDK>
ANDROID_SDK_ROOT=<your existing Android SDK>
```

On macOS, Azul archives may be app bundles, so the managed script sets
`JAVA_HOME` to `$AEM_HOME/current/java/Contents/Home`. AEM normalizes wrapped
Zulu 8 bundles to provide the same stable path used by newer JDKs. The installer
retains an existing Android SDK rather than moving it. For another shell, source
the file from a POSIX-compatible startup wrapper, or source it manually before
running tools that require Node or Java.

On Windows, `scripts/install.ps1` persists the same values for the current user
and adds `%AEM_HOME%\bin`, `%AEM_HOME%\current\node`,
`%AEM_HOME%\current\java\bin`, and Android tool directories to the front of
the user `Path`, moving entries an earlier install appended at the end. Restart
PowerShell, Command Prompt, Windows Terminal, and IDE terminals after running
it. The Windows installer keeps an `ANDROID_HOME` or `ANDROID_SDK_ROOT` already
set at user or machine scope. One set only in the installing PowerShell
session is persisted for the current user, with its tool directories on the
user `Path`; otherwise it uses `%AEM_HOME%\current\android` as the managed SDK
directory.

If you configure links manually, point `AEM_NODE_SYMLINK` and
`AEM_JAVA_SYMLINK` at safe, dedicated directory-link paths. AEM refuses to
replace a regular file or directory at either path. On Windows it falls back to
a directory junction when symbolic links are unavailable.

## Providers, Cache, and Upgrades

Node.js binaries and release metadata come from the official Node.js
distribution. Java JDKs come from Azul Zulu's public metadata API. Android
components are installed through Google's Android command-line tools. AEM
selects artifacts for the detected operating system and architecture; an
unsupported target fails instead of silently choosing another platform.

Every archive AEM downloads itself is verified before it is extracted: Node.js
archives against the release's `SHASUMS256.txt`, Zulu JDKs against the SHA-256
published by the Azul metadata API, and the Android command-line tools against
the checksum in Google's repository manifest (`sdkmanager` verifies the other
Android packages). A mismatch aborts the installation. Transient network
failures are retried a few times, and a download is only moved into place once
it is complete.

On Linux, AEM detects musl-based systems such as Alpine and installs the musl
builds of Zulu JDKs there. The official Node.js distribution publishes no musl
builds, so `aem install node` fails with an explanatory error on such systems;
install Node.js with the system package manager instead. Set `AEM_LIBC=musl`
or `AEM_LIBC=gnu` to override the detection.

Downloads are staged in `$AEM_HOME/tmp` and removed after an installation.
AEM has no persistent offline artifact cache yet, so a missing runtime or
Android package requires network access. Valid installed versions are reused,
making `aem setup` safe to repeat without re-downloading them.

AEM never upgrades a project runtime merely because a newer release exists.
Update the version in `aem.json` (or explicitly run `aem install`) and then
activate or set up that version. Update AEM itself with `aem update`, or by
installing a newer verified release archive or rebuilding a newer source
checkout; verify the result with `aem version`.

## Troubleshooting

Run `aem doctor` first. It reports the AEM home, install location, active
runtime links, and discovered Android components.

* **A runtime is installed but a command is not found:** start a new terminal,
  or source `$AEM_HOME/env.sh` on macOS/Linux. Confirm the active runtime with
  `aem current` and ensure the relevant `current` path precedes a system
  installation in `PATH`.
* **Java is selected but build tools cannot find it:** check `JAVA_HOME`. On
  macOS it normally ends in `current/java/Contents/Home`; on Linux and Windows
  it normally ends in `current/java`.
* **Android tooling is missing:** set `ANDROID_HOME` and `ANDROID_SDK_ROOT` to
  the SDK AEM manages or the SDK selected during installation, then ensure
  `platform-tools` and `cmdline-tools/latest/bin` are in `PATH`.
* **Windows activation cannot create a link:** use a dedicated link path and
  rerun the command. AEM attempts a symbolic link and then a directory junction;
  enable Developer Mode or use an elevated shell only if both fail.
* **A download fails:** check network/proxy settings, rerun with `aem --debug`,
  and retry. Staging files in `$AEM_HOME/tmp` are safe to remove after AEM is
  no longer running.
* **AEM keeps printing "Waiting for another aem process":** another `aem`
  command is working on the same runtime or SDK (for example a long download
  or `sdkmanager` run). Let it finish, or stop that process; its lock is
  released as soon as it exits. See
  [Running AEM Concurrently](#running-aem-concurrently).
* **`aem update` refuses a release without `checksums.txt.sig`:** the release
  predates release signing. Install it with `AEM_ALLOW_UNSIGNED_UPDATE=1` only
  if you trust it. A signature that fails to verify means the download must not
  be trusted; it cannot be overridden.

## Configuration Philosophy

AEM is a **project-defined environment manager**, not a framework compatibility manager.

For example, if a developer specifies:

```json
{
  "$schema": "https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/main/aem.schema.json",
  "runtime": {
    "node": "20.19.4",
    "java": "17"
  },
  "android": {
    "platforms": [
      "35"
    ],
    "buildTools": [
      "35.0.0"
    ],
    "ndk": [
      "27.0.12077973"
    ]
  }
}
```

AEM should install those requested versions.

AEM should **not**:

* Detect the React Native version.
* Inspect `package.json` to determine framework requirements.
* Automatically upgrade versions.
* Automatically downgrade versions.
* Replace requested versions with versions it considers more compatible.
* Infer dependency versions from a framework.

The project configuration is the source of truth.

## Releases

Tagged releases are built by GoReleaser in the `release` GitHub Actions
workflow. Each release publishes the archives, a `checksums.txt` with their
SHA-256 hashes, `checksums.txt.sig` (an Ed25519 signature of `checksums.txt`),
and a GitHub build-provenance attestation for the archives and
`checksums.txt`.

### Verifying Releases

What each path checks:

| Path | Signature on `checksums.txt` | SHA-256 of the archive |
| --- | --- | --- |
| `aem update` | Always, against the keys built into `aem` | Yes |
| `scripts/install.sh` | Always, against the keys listed in the script: with OpenSSL 3 (on `PATH` or Homebrew's `openssl@3`) or, otherwise, with `bc`. With neither it refuses to install unless `AEM_ALLOW_UNVERIFIED_INSTALL=1` is set | Yes |
| `scripts/install.ps1` | Always, against the keys listed in the script, with a built-in PowerShell Ed25519 verifier | Yes |

All three refuse a release that has no `checksums.txt.sig` unless
`AEM_ALLOW_UNSIGNED_UPDATE=1` is set. Use it only for releases published
before release signing:

```bash
curl -fsSL https://raw.githubusercontent.com/Adaptive-Cloud/aem-go/refs/heads/main/scripts/install.sh | AEM_ALLOW_UNSIGNED_UPDATE=1 bash
```

A signature that is present but malformed, made by an untrusted key, or does
not match `checksums.txt` is always refused; no variable overrides that.
`AEM_ALLOW_UNVERIFIED_INSTALL=1` only lets `install.sh` continue when the
machine has no way to check the signature (neither OpenSSL 3 nor `bc`); it
then checks only the SHA-256 checksum, so verify the archive's build
provenance yourself first (below). Always run the install scripts from the
repository URLs above, not from a release: the scripts carry the trusted keys.

To verify a downloaded archive by hand, check its build provenance with the
GitHub CLI:

```bash
gh attestation verify aem_1.2.3_linux_amd64.tar.gz --repo Adaptive-Cloud/aem-go
```

Or, from a source checkout, verify the signature with the `releasesign` tool
and then the checksum. Pass the paths of the downloaded `checksums.txt` and
`checksums.txt.sig`; `--aem-keys` checks them against the keys `aem update`
trusts (`internal/selfupdate/trusted_keys.go`):

```bash
go run ./internal/tools/releasesign verify --in checksums.txt \
  --sig checksums.txt.sig --aem-keys
grep ' aem_1.2.3_linux_amd64.tar.gz$' checksums.txt | sha256sum --check   # macOS: shasum -a 256 --check
```

### Release Signing (Maintainers)

The release workflow signs `checksums.txt` with the private key in the
`AEM_RELEASE_SIGNING_KEY` repository secret (Settings > Secrets and variables >
Actions). It refuses to run when the secret is missing or its public key is not
in `trustedReleaseKeys` (`internal/selfupdate/trusted_keys.go`). The trusted
list is read from the compiled Go package (`releasesign check-key`), so a key
left only in a comment does not count. GoReleaser's signs step runs
`releasesign sign`, which repeats that check and verifies the new signature
with the same code and keys as `aem update` before anything is published; the
workflow checks the signature once more before attesting the artifacts.

To create a signing key:

```bash
go run ./internal/tools/releasesign generate \
  --private-out aem-release-signing.key --public-out aem-release-signing.pub
```

The command prints the public key and its key id. Store the private key file
(a one-line base64 seed, mode `0600`) in an offline password manager or vault,
set it as the `AEM_RELEASE_SIGNING_KEY` secret, and then delete the local copy.
Never commit it. Add the public key to `trustedReleaseKeys` in
`internal/selfupdate/trusted_keys.go`, to `trusted_release_keys` in
`scripts/install.sh` (as `keyid:SPKI-base64`), and to `$trustedReleaseKeys` in
`scripts/install.ps1`; `TestInstallScriptsTrustTheSameKeys` fails if the lists
differ.

To rotate the key without breaking updates for installed builds:

1. Generate a new key and append its public key to all three trusted lists,
   keeping the old key.
2. Publish one release still signed with the old key, so installed builds pick
   up the new list.
3. Replace the `AEM_RELEASE_SIGNING_KEY` secret with the new private key.
4. Remove the old public key once older builds have had time to update.

If the old key is compromised, delete it (do not just comment it out) from all
three lists at once and publish a release signed with the new key. Builds that
trust only the old key must then be reinstalled with the install scripts,
fetched from the repository's `main` branch as shown in
[Installation](#installation): those copies carry the new key list and refuse
a release that is not signed by it.

## Contribution

Contributions are welcome!

This project is a personal initiative to learn Go while building a practical development environment management tool.

If you'd like to contribute:

1. Fork the repository.
2. Create a feature branch:

```bash
git checkout -b feature/your-feature
```

3. Make your changes.
4. Add or update tests.
5. Commit your changes:

```bash
git commit -m "Add some feature"
```

6. Push your branch:

```bash
git push origin feature/your-feature
```

7. Open a Pull Request.

Please make sure to write tests and document significant changes.

## Motivation

AEM has two primary goals.

### Learning Go

This project provides a practical way to learn and improve skills in:

* Go
* CLI development
* Cross-platform development
* API integration
* Package management
* Environment management
* Software distribution

### Reducing Development Environment Setup Time

Setting up development environments often involves repetitive manual work.

Developers may need to:

* Install a specific Node.js version.
* Install a specific JDK.
* Configure `JAVA_HOME`.
* Install Android SDK platforms.
* Install Build Tools.
* Install a particular NDK.
* Install CMake.
* Configure Android environment variables.
* Switch between different project environments.

AEM aims to automate this process.

A developer should be able to clone a project containing `aem.json` and run:

```bash
aem setup
```

to have the environment described by the project configuration ready to use.

## Future Plans

Potential future improvements include:

* CI/CD environment setup.
* Environment profiles.
* Improved configuration management.
* Additional runtime providers.
* More Android SDK components.
* Android Emulator management.
* Better cross-platform installers.
* Package manager integrations.
* Shell integration.
* Environment export/import.
* Improved caching and download management.
* More sophisticated version management.
* Reproducible development environments.

## Contact

Created by **firmajml**.

Feel free to open an issue for bugs, feature requests, suggestions, or questions.

Thank you for using Adaptive Environment Manager! 🚀
