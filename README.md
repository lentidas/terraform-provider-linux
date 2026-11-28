<h1 align="center" style="margin-top: 0px;">terraform-provider-linux</h1>

<div align="center">

![Release](https://img.shields.io/github/v/release/lentidas/terraform-provider-linux?style=for-the-badge) ![License](https://img.shields.io/github/license/lentidas/terraform-provider-linux?style=for-the-badge)
![Tests](https://img.shields.io/github/actions/workflow/status/lentidas/terraform-provider-linux/tests.yaml?style=for-the-badge&label=Tests)

</div>

OpenTofu/Terraform provider for managing Linux machines via SSH. It allows you to create and manage files, directories, and do anything else you have in mind through scripting.

## About this fork

While using the original `telkomindonesia/linux` provider to manage my Linux machines, I ran into a bug that led me down a rabbit hole of fixes: the provider panicked on refresh when a file it managed had been deleted from the host. The original code also seemed to be a bit unmaintained, and thinking about it, I realized that I could bring more improvements and maintenance to it, so I decided to create this fork.

Keeping in time with the current tides, I heavily used AI tools to assist in the review of the original code and in the first fixes of the provider. However, I made a conscious effort to aim for a reasonable balance between hardcore handmade code and full-on blind vibe-coded code.

The code inherited from the upstream project went through an independent review, also assisted by AI, and its findings are being fixed in small, tested releases (see the [changelog](CHANGELOG.md) and the pull requests). I use this provider in my own infrastructure, but I do not exclude the possibility of remaining issues, so **use it at your own risk**.

## But, why?!

In case you are wondering, yes, I'm aware OpenTofu/Terraform might not be the most usual choice for managing Linux machines. I've used Ansible before, quite extensively actually, but I always felt it lacked some stateful capabilities that I wanted. I'm also aware I could have simply used OpenTofu with the Ansible provider. Heck, for the stateful capabilities I could have also looked at OpenVox/Puppet.

Those are all valid remarks :slightly_smiling_face:

I decided to go down this path because:

1. I'm more used to OpenTofu and already manage most of my infrastructure with it
2. I felt that the `linux_script` resource of this provider is capable of everything I need, now that the code (for the `create`, `read`, `update` and `delete` operations) is cheaper to produce using AI tools.

In the end, as with everything else in a homelab, sometimes it is more of a personal choice rather than a strictly technical one.

Supported systems
-----------------

The provider manages Linux hosts over SSH. The commands it runs only rely on POSIX shell features and on the GNU-style `stat`, `cp`, `mv` and `scp`, so it is expected to work against any mainstream Linux distribution. It is only tested against Debian, which is what the maintainer uses, through the acceptance tests in `build/docker`. Other distributions, including BusyBox-based ones such as Alpine, are untested, and systems that are not Linux are not supported, because the provider reads ownership and modes with `stat -c`. Reports and fixes for other distributions are welcome.

Usage
-----

```hcl
provider "linux" {
    host = "127.0.0.1"
    port = 22
    user = "root"
    password = "root"
}

resource "linux_directory" "directory" {
    path = "/tmp/linux/dir"
    owner = 1000
    group = 1000
    mode = "755"
    overwrite = true
    recycle_path = "/tmp/recycle"
}

resource "linux_file" "file" {
    path = "/tmp/linux/file"
    content = <<-EOF
        hello world
    EOF
    owner = 1000
    group = 1000
    mode = "644"
    overwrite = true
    recycle_path = "/tmp/recycle"
}


locals {
    package_name = "apache2"
}

resource "linux_script" "install_package" {
    lifecycle_commands {
        create = "apt update && apt install -y $PACKAGE_NAME=$PACKAGE_VERSION"
        read = "apt-cache policy $PACKAGE_NAME | grep 'Installed:' | grep -v '(none)' | awk '{ print $2 }' | xargs | tr -d '\n'"
        update = "apt update && apt install -y $PACKAGE_NAME=$PACKAGE_VERSION"
        delete = "apt remove -y $PACKAGE_NAME"
    }
    environment = {
        PACKAGE_NAME = local.package_name
        PACKAGE_VERSION = "2.4.18-2ubuntu3.4"
    }
    triggers = {
        PACKAGE_NAME = local.package_name"
    }
}
```

Developing The Provider
-----------------------

### Local OpenTofu development

The provider is published on the OpenTofu registry as `registry.opentofu.org/lentidas/linux`, so a normal `required_providers` entry installs it. The steps below build and install a local package instead, which is useful to try a change before it is released.

Development tasks are defined in `mise.toml`, which also pins the Go version used locally and in CI. Install [mise](https://mise.jdx.dev/) and run `mise tasks` to list them. The first `mise run` asks you to trust the file (`mise trust`).

Build the provider into a filesystem mirror on your current platform:

```sh
mise run build-local
mise run test
```

For the Linux Management caller, set `LINUX_PROVIDER_REPO` to this checkout's absolute path, then run the following from the caller directory. Create the ignored mirror symlink once; its `provider-local.tfrc` restricts installation of this provider to that mirror, while other providers retain their normal installation method.

```sh
export LINUX_PROVIDER_REPO="/absolute/path/to/terraform-provider-linux"
mkdir -p .terraform
ln -s "$LINUX_PROVIDER_REPO/build/providers" .terraform/provider-mirror
TF_CLI_CONFIG_FILE="$PWD/provider-local.tfrc" tofu init
tofu validate
tofu plan
```

Pin the caller's `lentidas/linux` version to the version you built. No global OpenTofu configuration changes are needed. Once initialized, normal `tofu` commands use the installed local package.

When migrating an existing encrypted local state, run this command separately before `init`, with no concurrent state operations. OpenTofu locks the state and creates a backup. The existing variable file supplies the encryption passphrase; do not put its value on the command line.

```sh
tofu state replace-provider -auto-approve -var-file=terraform.tfvars \
  registry.opentofu.org/telkomindonesia/linux registry.opentofu.org/lentidas/linux
```

> [!IMPORTANT]
> Treat mirror package versions as immutable. For a subsequent patch, build with a new version (`mise run build-local <version>`) and bump the caller's version pin before initializing. Do not overwrite an installed package or disable lock-file checksum verification. A mirror-built lock entry only covers the platform on which it was generated.

The file and directory resources now forget genuinely missing paths during refresh so the next plan proposes recreation. Permission, command and SSH failures remain errors and retain the resource ID. Regression tests use a loopback-only SSH server that replies to commands without executing them; they do not require a Linux VM.

The available tasks are:

| Task | What it does |
| --- | --- |
| `mise run build` | Builds the provider binary into the current directory |
| `mise run build-local [version]` | Builds into the local OpenTofu mirror described above (default version `0.7.2`) |
| `mise run vet` | Runs `go vet` |
| `mise run test` | Runs the unit tests, including the nested SSH communicator module; extra `go test` arguments go after `--`, for example `mise run test -- -race -run TestLinuxFileRead` |
| `mise run testacc` | Starts the SSH server for the acceptance tests if needed, then runs them with OpenTofu |
| `mise run ssh-key` | Generates the throwaway SSH key pair of the acceptance tests unless it exists (also done by `ssh-up`) |
| `mise run ssh-up` / `mise run ssh-down` | Starts or removes the SSH server on its own |
| `mise run docs` | Regenerates `docs/` from the schema, templates and examples, then validates it |

The acceptance tests need an SSH server that root can log in to. [`build/docker`](build/docker) defines a disposable one (Debian with OpenSSH, built locally, no third-party image), authorizing a throwaway ed25519 key and the password `root`. `mise run ssh-key` generates the key pair into the git-ignored `build/ssh` directory when it does not exist, so no private key is committed; the tests read it from there, or from `TEST_ACC_LINUX_PROVIDER_PRIVATE_KEY_FILE`, and fall back to the password without it. It listens on `127.0.0.1:2222` only, and `testacc` points the tests there through `TEST_ACC_LINUX_PROVIDER_HOST` and `TEST_ACC_LINUX_PROVIDER_PORT` (see `mise.toml`). Docker with Compose is required, and the OpenTofu CLI the tests drive is installed by mise at the version pinned in `mise.toml`. To run the tests against another machine, set the `TEST_ACC_LINUX_PROVIDER_*` variables [read by the test code](linux/linux_test.go) yourself and call `go test` directly with `TF_ACC=1`.

> [!WARNING]
> Never point the acceptance tests at a machine that matters: they create, change and delete files as root.

### Documentation

The pages in `docs/` are generated by [tfplugindocs](https://github.com/hashicorp/terraform-plugin-docs) and must not be edited by hand. The reference sections come from the `Description` of every resource, data source and attribute in the Go schema, so a behavior change and its documentation belong in the same commit. The prose and examples around them live in `templates/` and `examples/`, in the paths tfplugindocs expects (see its [conventional paths](https://github.com/hashicorp/terraform-plugin-docs#conventional-paths)). Run `mise run docs` after changing any of them and commit the result. The `docs` workflow runs the same task and fails when the committed pages differ from the generated ones.

The OpenTofu registry reads the documentation from the repository at the release tag, preferring `docs/` in this layout, so the pages have to be committed before a release is tagged. A published version is immutable, so a fix to its documentation needs a new release. The `docs` task installs Terraform at the version pinned in `mise.toml`, because tfplugindocs only knows how to drive a Terraform CLI. The generator itself is pinned in `tools/go.mod`, a separate module, so that its dependencies do not change those of the provider.

### Continuous integration

The `tests`, `docs` and `goreleaser-check` workflows run on pull requests and on pushes to `main`, but their jobs only run when a file they depend on changed. The mapping lives in `.github/path-filters.yaml` and is evaluated by the reusable `changes-filter` workflow. The filtering is done with job-level conditions instead of `on.<event>.paths`, because a workflow that is not triggered never reports its checks, which would leave the required checks of the `main` ruleset pending forever, whereas a skipped job counts as passed. Add the path to the filter file when a workflow starts depending on a new file. The `commits-checks` workflow always runs, and a release pull request, which only touches the changelog and the version manifest, skips everything else.

### Releases and versioning

Versions follow [Semantic Versioning](https://semver.org/) and are derived by [release-please](https://github.com/googleapis/release-please) from the [Conventional Commits](https://www.conventionalcommits.org/) merged into `main` (for example `fix: ...` or `feat: ...`), which the `commits-checks` workflow verifies on pull requests. Release-please keeps a `chore: release <version>` pull request open with the changelog. Merging it creates the `v<version>` tag and GitHub release, and the tag triggers GoReleaser to build, sign and attach the provider archives. While the major version is 0, a breaking change bumps the minor version and a feature bumps the patch version. The version history before the fork is excluded through `bootstrap-sha` in `.release-please-config.json`, which can be removed once the first release pull request is merged.

The workflows read their credentials from repository secrets (for example `REPOSITORY_BOT_APP_ID` for the GitHub App and `GPG_PRIVATE_KEY` for signing); see `.github/workflows/` for the complete list. A GitHub App token is used instead of `GITHUB_TOKEN` because tags created with the latter do not trigger the release workflow. Dependency updates come from Renovate, configured in `.renovaterc.json`.

#### Publishing to the OpenTofu registry

The provider is listed on the [OpenTofu registry](https://github.com/opentofu/registry), which indexes the GitHub releases of this repository, so every new release appears there on its own. The Terraform registry is not used. A listing needs two one-time submissions, made through the issue forms of the registry in the GitHub web interface: the [signing key form](https://github.com/opentofu/registry/issues/new?assignees=&labels=provider-key%2Csubmission&projects=&template=provider_key.yml&title=Provider+Key%3A+) with the public half of the release signing key (`gpg --armor --export <key id>`), and the [provider form](https://github.com/opentofu/registry/issues/new?assignees=&labels=provider%2Csubmission&projects=&template=provider.yml&title=Provider%3A+) with the repository. They only need repeating if the signing key changes or the repository moves.

> [!IMPORTANT]
> The registry does not process issues created with the `gh` CLI or the API, so use the web forms.

The registry reads the signed `SHA256SUMS` file and its `.sig` signature from each release, so a release is only accepted when it is signed with a submitted key. A `terraform-registry-manifest.json` asset is optional: without it the registry assumes protocol version `5.0`, which is what this SDK v2 provider speaks. Published versions are immutable, so a fix always needs a new release. To move from a local package to the published one, run `tofu init -upgrade` and review the regenerated lock file.
