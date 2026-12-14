<!-- SPDX-License-Identifier: Apache-2.0 -->

# Design 0001: build HeimdallOS images from versionless recipes

Status: accepted
Tracking: HeimdallOS/heimdall#66

## Summary

A user describes a custom HeimdallOS image once, in a small YAML file called an image recipe: which system extensions to add, which kernel arguments, which board overlay and which META values.
The recipe does not name a HeimdallOS version, and the SHA-256 hash of its canonical form is its ID.
The imager builds an image from a recipe with one `docker run` command and prints the ID, so a user can build offline, on their own machine, with nothing but Docker.
The image-builder service stores recipes, builds any image for any recipe and version on demand in Kubernetes Jobs, keeps the results in an OCI registry and an object store, signs them, and serves installer images through a read-only OCI registry endpoint, so that `talosctl upgrade --image <host>/installer/<recipe-id>:<version>` moves a node to a new version with the same extensions.

## Why

A HeimdallOS node gets software that has to run on the host, such as the iSCSI tools that Longhorn needs or a guest agent for a hypervisor, as system extensions: container images whose files are merged into the root file system at boot.
Extensions are part of the boot image, so adding one means building a new installer image and upgrading the node to it.
The imager does this today, as the [system extensions guide](https://heimdallos.github.io/docs/how-to/system-extensions/) shows, but the user has to list every extension as a full image reference and pass every kernel argument as a flag.
On the next release the user has to find the extension versions that work with it and type the same list again; an upgrade that forgets one extension removes it from the node without an error.
Nothing on the node or in the registry records which customisation the node runs.

Talos users solve this with Sidero's hosted Image Factory at `factory.talos.dev`.
It builds only Talos images, from Sidero's own artefacts, and a node that boots or upgrades from it needs network access to Sidero's service.
HeimdallOS images cannot come from there, and a cluster in an air-gapped network cannot use a hosted service at all.

## Goals

- One file describes a customisation for every HeimdallOS version, and one ID names it.
- The same recipe ID with another version gives the image for that version, so an upgrade keeps the extensions.
- A local build needs one command and no service, and works offline once the images it needs are in a local registry.
- A service builds images on demand, caches them, and serves installer images in a form that `talosctl upgrade` accepts as it is.
- The same recipe, version and imager produce the same bytes, locally and in the service.
- Every artefact the service publishes is signed.

## Non-goals

- A web interface for composing recipes. The API and the YAML file come first.
- Building system extensions. The catalog points at extension images that are built elsewhere.
- Serving the Talos API or Sidero's Image Factory API. Clients that speak that API are not a target. (Design 0002 later added the Image Factory API as a separate layer on top of recipes.)
- Public multi-tenant hosting with quotas and accounts. The first deployment is internal to one organisation.

## Clean room

The service is written from scratch under Apache-2.0.
Its authors did not open, read or search the code of `siderolabs/image-factory`, nor Sidero's documentation of the Image Factory and its schematics.
The design comes from the description in HeimdallOS/heimdall#66 and from the HeimdallOS imager (`cmd/installer` and `pkg/imager` in HeimdallOS/heimdall), which is our code.
The README records the same statement.

## Design

### The recipe

A recipe is a YAML document with four optional fields:

```yaml
# Extensions by name, resolved per HeimdallOS version from the catalog.
extensions:
  - iscsi-tools
  - util-linux-tools
# Extra kernel arguments, appended to the defaults in this order.
kernelArgs:
  - console=ttyS0,115200
# A board overlay by name, with options passed to the overlay.
overlay:
  name: rpi_generic
  options:
    configTxtAppend: dtoverlay=disable-bt
# Values written to the META partition, keyed by a number from 1 to 255.
meta:
  - key: 0x0a
    value: '{"externalIPs": ["192.0.2.10"]}'
```

The parser rejects unknown fields, so a typing mistake in a field name is an error and not an ignored line.
It also checks the values:

- An extension name contains lower-case letters, digits and hyphens, and starts with a letter or digit.
- A kernel argument is not empty and contains no whitespace, because the imager takes one argument per flag and the kernel splits its command line on spaces.
- A META key is a number from 1 to 255 (0 is reserved), and no key appears twice.
- An overlay has a name; its options are a map from a name to a string.
- The whole document is at most 64 KiB.

### The canonical form and the recipe ID

Two recipes that build the same image must have the same ID, even when the user wrote them differently.
The canonical form is a JSON encoding of the recipe with these rules:

- Fields that are empty are left out, so an empty recipe is `{}`.
- Object keys are sorted, and there is no whitespace between tokens.
- Extensions are a set: they are sorted and duplicates are removed. The imager merges extensions in the order it receives them, and sorting fixes that order.
- Kernel arguments are a sequence: their order is kept, because the kernel and the init system take the last value of a repeated argument. Surrounding whitespace is removed.
- META values are sorted by key.
- Overlay options are a JSON object, so their keys are sorted.

The recipe ID is the SHA-256 hash of the canonical form, written as 64 lower-case hexadecimal digits:

```console
$ image-builder recipe id recipe.yaml
6d1b0e6c...  (64 hex digits)
```

The canonical form carries no format version.
A field added later is empty in every existing recipe and is therefore left out of its canonical form, so existing IDs do not change.
If a later change has to alter the meaning of an existing field, it will add a new field instead.

The code that parses, normalises and hashes recipes is the Go module `github.com/HeimdallOS/image-builder/recipe`.
It depends only on a YAML parser and `golang.org/x/mod`, so the imager in HeimdallOS/heimdall imports it without pulling the dependencies of the service into the operating system build.
The imager and the service compute IDs with the same code.

### The catalog

A recipe names extensions; the catalog says which image each name means for each HeimdallOS version.
It is a YAML file in the recipe module, `recipe/catalog/catalog.yaml`, embedded into every program that uses the module:

```yaml
extensions:
  - name: iscsi-tools
    description: iSCSI initiator daemon and tools, for storage such as Longhorn and OpenEBS.
    images:
      - since: v1.15.0-0
        image: ghcr.io/siderolabs/iscsi-tools:v0.2.0@sha256:5c887eff...
overlays:
  - name: rpi_generic
    description: Raspberry Pi 4 and earlier boards, and the Compute Modules.
    arch: arm64
    images:
      - since: v1.15.0-0
        image: ghcr.io/siderolabs/sbc-raspberrypi:v0.3.0@sha256:6f4e5295...
```

Each image entry covers the versions from `since` (inclusive) to `until` (exclusive, optional); the entries of one name must not overlap.
Every image is pinned by digest, so a tag that moves does not change what a recipe builds.
When an extension gets a new version for future releases, the maintainers set `until` on the old entry and add a new one; the entries for released versions never change, so the same recipe and version resolve to the same images today and next year.
A unit test checks that every entry is pinned by digest and that no ranges overlap.

HeimdallOS does not build its own extensions yet.
The first catalog lists extensions from [siderolabs/extensions](https://github.com/siderolabs/extensions) and overlays from [siderolabs/sbc-raspberrypi](https://github.com/siderolabs/sbc-raspberrypi), both published under the Mozilla Public License 2.0, that contain no kernel modules.
An extension with kernel modules has to be built against the HeimdallOS kernel and signed with its module signing key, because the kernel only loads signed modules (`module.sig_enforce=1`); such extensions join the catalog when HeimdallOS builds them.

Resolution turns a recipe, a version and an architecture into a build plan: the extension image references in canonical order, the kernel arguments, the overlay name and image with its options, and the META values.
Resolution fails with an error that names the problem: an extension that the catalog does not know (with the list of names it does know), an extension that has no image for the version, or an overlay that does not exist for the architecture.

### Local build with one command

The imager gets two flags and one subcommand:

- `--recipe <path>` reads a recipe, resolves it for the version of the imager and the target architecture, and builds the requested profile with it. It prints the recipe ID before it starts.
- `--extensions-catalog <path>` replaces the embedded catalog, for a user who mirrors the extension images or needs an extension that was added after the imager was released.
- `imager recipe id <path>` prints the recipe ID without building anything.

A full local build of an ISO looks like this:

```console
$ docker run --rm -v "$PWD:/out" ghcr.io/heimdallos/imager:v1.15.0 --recipe /out/recipe.yaml iso
recipe ID: 6d1b0e6c...
...
output asset path: /out/metal-amd64.iso
```

The installer image is built the same way, with `installer` instead of `iso`, and pushed to the user's own registry with a tag that carries the recipe ID and the version, so that the tag says exactly what the image contains:

```console
$ crane push installer-amd64.tar registry.example.com/installer:6d1b0e6c...-v1.15.0
```

`--recipe` cannot be combined with `--system-extension-image`, `--extra-kernel-arg`, `--meta` or the overlay flags, because the recipe ID would then not describe the image.
The imager image sets `SOURCE_DATE_EPOCH` to the commit time of its release, so two builds of the same recipe with the same imager produce the same bytes unless the user overrides the variable.

### The service

image-builder is a Go program that runs in a Kubernetes cluster as a Deployment with one replica.
It listens on two ports: the public API on 8080, and on 8081 an internal endpoint that only its own build Jobs call.

#### API

| Method and path | What it does |
|---|---|
| `POST /recipes` | Parses and validates the recipe in the body (YAML or JSON), checks that the catalog knows every extension and overlay, stores the canonical form and returns `{"id": "..."}`. Posting the same recipe twice returns the same ID. |
| `GET /recipes/<id>` | Returns the canonical form of a stored recipe. |
| `GET /image/<id>/<version>/<kind>` | Returns the image. `<kind>` is an imager profile (`iso`, `metal`, `installer`, `secureboot-iso`, `aws`, ...) or `kernel`, `initramfs` or `cmdline`; the query parameters `arch` (default `amd64`) and `platform` (default `metal`, for the last three kinds) select the variant. |
| `GET /image/<id>/<version>/<kind>.bundle` | Returns the Sigstore bundle with the cosign signature of that image. |
| `GET /pxe/<id>/<version>?arch=amd64` | Returns an iPXE script that boots the kernel and initramfs of the recipe. |
| `GET /v2/...` | A read-only OCI distribution endpoint that serves installer images as `installer/<id>:<version>`. |
| `GET /healthz`, `GET /metrics` | Health check and Prometheus metrics. |

An image request for a recipe that the service does not store returns 404 with the message `recipe <id> is not stored; POST it to /recipes first`.
A request for a version without an imager image returns 404 and names the image it looked for.

#### Building on demand

A request for an image that is in the cache streams it from the object store.
Otherwise the service starts a build and holds the request until the build finishes, up to the request wait limit (`--request-wait`, 15 minutes by default); after that it answers `202 Accepted` with `Retry-After`, and the build continues.
Requests for the same image share one build.

A build runs as a Kubernetes Job with two containers:

1. The init container runs `ghcr.io/heimdallos/imager:<version>`, pinned by the digest that the service resolved when it accepted the request. Its arguments come from the build plan, written as imager flags (`--system-extension-image`, `--extra-kernel-arg`, `--meta`, `--overlay-name`, `--overlay-image`, `--overlay-option`), so the service builds every HeimdallOS version, including those whose imager predates `--recipe`. It writes to an `emptyDir` volume.
2. The main container runs the image-builder image with the `upload` subcommand. It sends the output directory as a tar stream to the internal endpoint, with a token that the service generated for this build and keeps only in memory.

The Job has no service account token, a deadline (`--build-timeout`, 20 minutes by default), no retries and a time-to-live after it finishes.
`--max-concurrent-builds` (2 by default) limits how many Jobs run at once; other builds wait in a queue.
When a Job fails, the service reads the last lines of the imager log and returns them in the error, so the user sees why the build failed.

The service then signs the result and stores it.
Files go to the object store under `images/<id>/<version>/<arch>/<kind>/<file>`, next to a `build.json` that records the recipe ID, the version, the imager digest, the resolved extension images, `SOURCE_DATE_EPOCH` and the SHA-256 of every file.
Installer images go to the OCI registry given by `--installer-repository` with the tag `<id>-<version>`.
The object store is S3-compatible storage, or a directory for a single-node installation.

The same build logic runs with a second backend, `--builder=docker`, that starts the imager with `docker run` on the machine where the service runs.
It serves the end-to-end test in CI and small installations without Kubernetes.

#### Reproducible builds

The service passes `SOURCE_DATE_EPOCH` to the imager: the value from the environment of the imager image if it sets one, and otherwise the creation time of that image.
With the imager pinned by digest and the extensions pinned by digest in the catalog, the same request produces the same bytes on every build, and an artefact built by the service matches one built locally with the same imager.
The end-to-end test builds the ISO twice and compares the hashes.

#### Installer images for `talosctl upgrade`

The node pulls an installer image during an upgrade, so the service answers the OCI distribution API for the repository `installer/<id>`:

- `GET /v2/` answers 200, as a registry does.
- `GET` or `HEAD /v2/installer/<id>/manifests/<version>` builds the installer for the configured architectures if it is not cached, pushes it to the backing registry and returns its manifest.
- Manifests requested by digest, the digest-based tags under which cosign stores signatures (`sha256-<hex>` and `sha256-<hex>.sig`), and blobs are read from the backing registry and streamed to the client.
- Every other method answers 405: the endpoint is read-only.

With the service at `images.example.com`, a node upgrades to version v1.15.1 with the extensions of its recipe in one command:

```console
$ talosctl -n 10.5.0.5 upgrade --image images.example.com/installer/6d1b0e6c...:v1.15.1
```

#### Network boot

`GET /pxe/<id>/<version>` returns an iPXE script that loads the kernel and the initramfs from the service and passes the kernel command line of the recipe:

```
#!ipxe
kernel http://images.example.com/image/<id>/v1.15.0/kernel?arch=amd64 talos.platform=metal console=tty0 ...
initrd http://images.example.com/image/<id>/v1.15.0/initramfs?arch=amd64
boot
```

The command line comes from the imager (`cmdline` output kind), so it contains the defaults of that version and the kernel arguments of the recipe.

#### Signing

Every artefact is signed with cosign.
`--signing=key` signs with a private key from a Kubernetes Secret that the operator creates (`cosign.key` and `cosign.password`); the service refuses to start in this mode without the key.
`--signing=keyless` signs with an identity from the environment, such as the OIDC token of a GitHub Actions job, and records the signature in the public transparency log; the end-to-end test uses it.
`--signing=none` turns signing off, for a test instance.
Files get a Sigstore bundle (`.bundle`) next to them in the object store, which `cosign verify-blob --bundle` checks; installer images get a cosign signature in the backing registry, which the proxy serves under the digest-based tags that cosign looks for, so `cosign verify --key cosign.pub images.example.com/installer/<id>:<version>` works through the service.

#### Secure Boot

Secure Boot images are off by default: a request for a `secureboot-*` profile answers 400 with `Secure Boot signing is not configured on this service`.
An operator who wants them creates a Secret with the signing key and certificate for the unified kernel image (`uki-signing-key.pem`, `uki-signing-cert.pem`) and the PCR signing key (`pcr-signing-key.pem`), in the layout that the imager reads from `/secureboot`, and starts the service with `--secureboot-secret <name>`.
The service mounts that Secret only into the imager container of Secure Boot builds.

## Compatibility

Nothing changes for an existing node or machine configuration.
The installer image that the service builds is the one the imager builds today; `talosctl upgrade` cannot tell it from an image pushed by hand.
The imager keeps every existing flag and behaves as before when `--recipe` is not given.
Setting `SOURCE_DATE_EPOCH` in the imager image makes timestamps in the artefacts equal to the commit time of the release instead of the build time; no tool depends on those timestamps.

## Security

- The service holds the cosign key and, when it is configured, the Secure Boot keys. Build Jobs never see the cosign key; the Secure Boot Secret is mounted only into the imager container of Secure Boot builds.
- Build Jobs run third-party extension images inside the imager, so they get no service account token and no access to the object store or the registry. They can only upload their output, with a token that is valid for one build.
- Only extensions and overlays from the catalog can be built, so a request cannot make the service pull an arbitrary image.
- The API has no authentication in the first version. The test instance is reachable only inside the cluster; a public deployment needs an authenticating proxy in front of `POST /recipes`, and limits on stored recipes, which are planned work.
- The OCI endpoint is read-only and serves only the repository `installer/<id>`.
- Request bodies are limited to 64 KiB, and only a known set of path patterns is routed.

## Testing

- Unit tests check parsing, normalisation and IDs against golden files in `recipe/testdata`: each case has a recipe, its canonical form and its ID, and a recipe written differently but meaning the same must have the same ID.
- Unit tests check resolution against the catalog and the rules of the catalog itself.
- API tests drive the HTTP handlers and the OCI endpoint with a fake builder and an in-memory registry.
- The end-to-end workflow runs on the self-hosted runners (`[self-hosted, heimdall, kvm]`). It starts the service with the Docker builder and keyless signing, posts a recipe with one extension, downloads an ISO twice and compares the hashes, verifies the signature, pulls the installer through the OCI endpoint with `crane`, and boots the ISO in QEMU with SeaBIOS until the console shows that the extension was loaded.

## Alternatives

- **Run Sidero's Image Factory.** Its code is MPL-2.0, and the roadmap first planned to run it as it is. It is built around Sidero's artefacts and schematics, and we want a design that we own and can explain from first principles, without reading code we would then have to keep compatible with.
- **Hash the YAML text as it is.** Formatting, comments and the order of extensions would then change the ID, so two users with the same image would get different IDs.
- **Put the HeimdallOS version into the recipe.** Then an upgrade would need a new recipe and a new ID, which defeats the purpose: the ID should name the customisation, and the version is a separate coordinate.
- **Name extensions by image reference in the recipe.** A recipe would then work for one version only, because every release needs its own extension versions.
- **Have the Job write to the object store and the registry itself.** Each Job would need the storage credentials, and Jobs run third-party code. Uploading through the service keeps the credentials in one process.
