<!-- SPDX-License-Identifier: Apache-2.0 -->

# Design 0002: serve the Image Factory API next to image recipes

Status: accepted
Tracking: HeimdallOS/heimdall#66

## Summary

image-builder accepts schematics in the format of Sidero's Image Factory, returns the same schematic ID that `factory.talos.dev` returns for the same document, translates each schematic into an image recipe, and serves images, network boot scripts and installer images under the paths that Image Factory clients use.
A user who downloads images or upgrades nodes with a schematic ID changes only the host name to move to HeimdallOS.
The layer is a separate package, `internal/factory`, on top of the recipe core of [design 0001](0001-image-recipes.md); recipes, recipe IDs and the catalog do not change.

## Why

Users of Talos Linux address their images by schematic ID.
Their machine configurations name installers such as `factory.talos.dev/installer/<schematic-id>:<version>`, their PXE servers chain `/pxe/<schematic-id>/<version>/metal-amd64`, and Omni stores a schematic ID for every machine.
Design 0001 gave HeimdallOS its own recipe format and left this API out of scope, so a user who moves to HeimdallOS has to rewrite every one of those references by hand and work out the recipe that matches each schematic.
The community asked on 14 December 2026 for a way to keep the IDs and paths, so that a move needs no more than a new host name.

## Goals

- `POST /schematics` takes a schematic in YAML or JSON and returns the schematic ID that `factory.talos.dev` returns for the same bytes.
- Each schematic maps to exactly one recipe, and the service shows the mapping in both directions.
- The image paths, network boot paths and installer repositories that Image Factory clients use work with a schematic ID, and build with the HeimdallOS imager.
- Official extension names, such as `siderolabs/iscsi-tools`, map to the extension catalog, and an extension that the catalog lacks is an error that names it.
- A command prints the recipe ID and the installer reference that replace a schematic ID for a given HeimdallOS version.

## Non-goals

- The Enterprise features of the Image Factory: accounts, schematic owners, API tokens, checksums, SBOM, VEX and scan reports.
- The web interface and its helper API (`/versions`, `/version/<v>/extensions/official`, `/api/...`), and `talosctl` downloads.
- Proxying Sidero's source images under `siderolabs/`.
- Schematic fields that recipes do not express: an embedded machine configuration, the choice of bootloader, and Secure Boot key enrolment options. Each of them is an error that says what to do instead.

## What we read

The recipe core stays a clean room, as design 0001 describes. For this layer the maintainers allowed reading two files of `siderolabs/image-factory` at commit `3877f98c9b4f8bb613f6d6071ddbc33afe38eb54`, both under the Mozilla Public License 2.0:

- `docs/api.md`, the description of the HTTP, PXE and OCI registry API;
- `pkg/schematic/schematic.go`, the schematic data model, its decoding and its ID.

We also read `pkg/machinery/imager/imageropts` of Talos for the names of the bootloader values; the same file is in HeimdallOS/heimdall.
No other file of the Image Factory was opened, and no Sidero documentation outside that repository.

The schematic ID is the SHA-256 hash of the YAML encoding of a Go struct, so the field order and YAML tags of the struct are part of the ID.
`internal/factory/schematic/schematic.go` therefore follows the data model of `pkg/schematic/schematic.go` and keeps its MPL-2.0 notice, with a header that names the source and the commit.
Every other file of the layer is new code under Apache-2.0.

## Design

### Schematic IDs

`schematic.Unmarshal` decodes a document with unknown fields rejected, as the Image Factory does, and `Schematic.ID` hashes the YAML encoding with `go.yaml.in/yaml/v4`.
An empty document is an error, as it is on `factory.talos.dev`.

The public Image Factory runs v1.8.0, built with `go.yaml.in/yaml/v4 v4.0.0-rc.6`.
image-builder uses v4.0.0, which encodes one class of strings differently: the strings that YAML 1.1 reads as booleans (`y`, `yes`, `on`, `off`, `no`, `n` and their capitalised forms) get double quotes instead of single quotes.
The quotes are hashed, so `extraKernelArgs: ["yes"]` would get a different ID.
`quoteYAML11Booleans` walks the YAML node tree before encoding and sets single quotes on those strings, which gives the bytes that `factory.talos.dev` returns.
Image Factory v1.9.0, released on 10 December 2026, moved to v4.0.0; if Sidero deploys it and the IDs of such schematics change, the golden test below shows it on the next refresh of the fixtures.

### Golden tests

`internal/factory/schematic/testdata` holds sixteen schematic documents and `factory-responses.json` with the responses of `POST https://factory.talos.dev/schematics` for them, fetched once on 14 December 2026.
The inputs cover an empty document, which the Image Factory refuses, the default schematic, extensions in two orders, kernel arguments, META values with hexadecimal and decimal keys, overlays with flat and nested options, every community field in an unusual key order as YAML and as JSON, bootloader values, YAML 1.1 booleans in values and keys, Unicode and characters that need quoting, and a list with a repeated extension.
The test checks that the canonical encoding and the ID equal the recorded response byte for byte, and that the canonical encoding hashes to the same ID when it is read again.

### Translation

`factory.Translate` turns a schematic into a recipe:

| Schematic field | Recipe |
|---|---|
| `customization.systemExtensions.officialExtensions` | `extensions`, without the `siderolabs/` prefix. The name must be in the catalog. |
| `customization.extraKernelArgs` | `kernelArgs`, in the same order. |
| `customization.meta` | `meta`. |
| `overlay.name`, `overlay.options` | `overlay`. The catalog must list the overlay with an image from the repository in `overlay.image`, with or without `ghcr.io/`. Options become strings; lists and maps are an error, because the imager takes options as `--overlay-option key=value`. |
| `customization.diskImage.sectorSize` | Not in the recipe. 4096 selects the `metal-4k` profile for metal disk images. |
| `customization.secureboot` | Not in the recipe. Accepted, and an error only for Secure Boot images. |
| `customization.embeddedMachineConfiguration`, `customization.bootloader`, `owner` | Rejected with a message that says what to use instead. |

The translated recipe goes through `recipe.Parse`, so it obeys the rules of a recipe written by hand and gets the same ID.
Extensions are a set in a recipe and a list in a schematic, so two schematics that list the same extensions in different orders have different schematic IDs and the same recipe ID.
The public Image Factory accepts a repeated extension; the layer accepts it too, and the recipe keeps it once.

Translation happens when a schematic is posted.
An extension that the catalog lacks makes `POST /schematics` answer 400 with the name and the list of catalog extensions, so the user learns about it before a node tries to boot or upgrade.

### Storage and mapping

`POST /schematics` stores the translated recipe through the service, as `POST /recipes` would, and then stores `factory/schematics/<schematic-id>.json` with the canonical schematic and the recipe ID, and adds the schematic ID to the sorted list in `factory/recipes/<recipe-id>.json`.
Both files live in the object store of the recipes.
The list is updated under a process lock, which is enough because the service runs as one replica.

### API

The layer is on by default and `--image-factory-api=false` turns it off.

| Method and path | What it does |
|---|---|
| `POST /schematics` | Returns `201` with `{"id", "schematic", "recipeID"}`; `id` and `schematic` are the fields of the Image Factory. |
| `GET /schematics/<id>` | Returns the canonical schematic as `application/yaml`. |
| `GET /schematics/<id>/recipe` | Returns the schematic ID, the recipe ID and the recipe. |
| `GET /recipes/<id>/schematics` | Returns the IDs of the schematics that translate to the recipe. |
| `GET /image/<schematic-id>/<version>/<path>` | Builds or serves the image that an Image Factory path names. |
| `GET /pxe/<schematic-id>/<version>/<platform>-<arch>` | Returns an iPXE script with Image Factory paths for the kernel and the initramfs. |
| `GET /v2/installer/<schematic-id>/...`, `GET /v2/metal-installer/<schematic-id>/...` | Serve the installer of the recipe as an OCI image. |

`GET /image/<id>/...` and `/v2/installer/<id>/...` already exist for recipes.
A recipe ID and a schematic ID are both SHA-256 hashes of different documents, so the service looks the ID up among the stored schematics first and treats it as a recipe ID when it is not there.
The version may be written without its `v`, as the Image Factory allows.

Image paths map to image-builder requests:

| Image Factory path | image-builder kind |
|---|---|
| `kernel-<arch>`, `initramfs-<arch>.xz` | `kernel`, `initramfs` with the metal platform |
| `cmdline-<platform>-<arch>` | `cmdline` with that platform |
| `metal-<arch>[-secureboot].iso` | `iso`, `secureboot-iso` |
| `metal-<arch>[-secureboot]-uki.efi` | `metal-uki`, `secureboot-metal-uki` |
| `installer-<arch>[-secureboot].tar`, `metal-installer-<arch>[-secureboot].tar` | `installer`, `secureboot-installer` |
| `<platform>-<arch>[-secureboot].<format>` | the imager profile `[secureboot-]<platform>`, or `metal-4k` |

Each imager profile fixes the format and compression of its disk image.
When the file that the imager wrote has a different name than the path, for example `metal-amd64.raw.zst` for a request of `metal-amd64.raw.xz`, the service answers 400 and names the path to use.
ISO, UKI and installer files for other platforms than metal, Secure Boot command lines, network boot of Secure Boot images, Secure Boot installers in the registry, installers for other platforms and the `latest` tag answer with an error that names the alternative.
Secure Boot images need `--secureboot-secret`, as for recipes.

### Migration command

`image-builder factory migrate <schematic-id> --version <v> --image-builder <host>` downloads the schematic from `--factory-url` (`https://factory.talos.dev` by default), checks that it hashes to the ID it asked for, translates it, resolves the recipe against the catalog for the version, and prints the recipe ID, the recipe, the installer reference and the `talosctl upgrade` command.
It also takes a schematic file.
`image-builder factory id <file>` prints the schematic ID of a file without any network access.

## Compatibility

Recipes, recipe IDs, the catalog and every existing path behave as before.
The only existing paths that change are `/v2/<repo>/<id>/...` other than `installer`: they answered `NAME_UNKNOWN` before and answer it now with a message that names the repositories that exist, unless the repository is `metal-installer`.

## Security

- The layer adds no new kind of build: every image comes from a recipe that the catalog resolves, so a schematic cannot make the service pull an image outside the catalog.
- `POST /schematics` has the same 64 KiB limit and the same lack of authentication as `POST /recipes`; the advice of design 0001 to put an authenticating proxy in front of it applies to both.
- The migration command downloads at most 64 KiB with a 30-second deadline and refuses a document that does not hash to the requested ID.

## Testing

- Golden tests of schematic IDs against the responses of `factory.talos.dev`.
- Unit tests of the translation, including every rejected field, and of the path mapping, including every unsupported path.
- API tests with the fake builder: posting a schematic, the mapping endpoints, an image through a Factory path served from the same cache as its recipe, the iPXE script, installers under `installer/` and `metal-installer/`, and the errors.
- The end-to-end workflow on the self-hosted runners posts a schematic, builds the ISO through `metal-amd64.iso` on one instance and through the recipe path on another, compares the hashes, and boots the ISO in QEMU.
- `hack/e2e-factory-upgrade.sh` posts the schematic to `factory.talos.dev` and to the service and compares the IDs, downloads an ISO and an iPXE script by Image Factory paths, boots the Talos Linux v1.14.8 ISO of the same schematic from Sidero's Image Factory in QEMU, installs it as a single control plane node, and upgrades it with Sidero's `talosctl upgrade --image <service>/installer/<schematic-id>:<version>`. It then checks that the node reports the HeimdallOS version and runs the extension. The node runs no Kubernetes, so the upgrade skips the drain. The workflow records the script with asciinema for the documentation.

## Alternatives

- **Run Sidero's Image Factory.** It builds only from Sidero's artefacts, as design 0001 explains.
- **Make schematics the native format.** The recipe format is versionless and sorted, which gives one ID per customisation; schematic IDs depend on list order and on the YAML library. Keeping recipes as the core and schematics as a layer keeps both properties.
- **Import the Image Factory package.** It pulls in Talos machinery and the dependencies of the Image Factory; the data model is one small file, which we keep under MPL-2.0 instead.
- **Accept unknown extensions at `POST /schematics` and fail at build time.** A node would then fail during boot or upgrade, long after the user posted the schematic.
