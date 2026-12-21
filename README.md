# image-builder

image-builder builds HeimdallOS boot images from image recipes. A recipe is a small YAML file that lists system extensions, kernel arguments, a board overlay and META values without naming a HeimdallOS version. The SHA-256 hash of its canonical form is the recipe ID, and the same ID with another version gives the matching image for that version, so a node keeps its extensions across upgrades.

There are two ways to build from a recipe. The imager builds one image locally with `docker run` and needs no service. The image-builder service, in this repository, stores recipes and builds any image on request: ISO, disk images, cloud images, network boot files, and installer images that `talosctl upgrade` pulls straight from the service. The design is in [docs/design/0001-image-recipes.md](docs/design/0001-image-recipes.md), and the user guide is on the website at [Build custom images](https://heimdallos.github.io/docs/how-to/custom-images/).

## Installing the command

The `image-builder` command prints recipe IDs and migrates Image Factory schematics without a running service. On macOS and Linux, install it with Homebrew:

```console
$ brew install heimdallos/tap/image-builder
$ image-builder --version
```

Every v* release also carries archives for Linux and macOS, amd64 and arm64, with their checksums in `checksums.txt`.

## Recipes

```yaml
extensions:
  - iscsi-tools
  - util-linux-tools
kernelArgs:
  - console=ttyS0,115200
overlay:
  name: rpi_generic
  options:
    configTxtAppend: dtoverlay=disable-bt
meta:
  - key: 0x0a
    value: '{"externalIPs": ["192.0.2.10"]}'
```

Every field is optional. Extensions are a set, so their order and repetitions do not change the ID; kernel arguments keep their order, because the kernel takes the last value of a repeated argument. Not every image can carry every field, so the service leaves out what the imager does not accept for a kind. A kernel and an initramfs carry neither kernel arguments nor META values; the `cmdline` part and the iPXE script carry the kernel arguments instead. An installer carries no META values, because the imager writes META only into disk images and ISOs. Print the ID of a recipe without building anything:

```console
$ image-builder recipe id recipe.yaml
caf8614f0f3ed6d650dd347d6a732170b3a16a18df089eaf716643b45f112a3a
```

The Go module `github.com/HeimdallOS/image-builder/recipe` parses recipes and computes IDs; the imager in HeimdallOS/heimdall uses the same module. The golden files in [recipe/testdata](recipe/testdata) pin the canonical form and the ID of each example.

## The catalog

A recipe names extensions, and the catalog in [recipe/catalog/catalog.yaml](recipe/catalog/catalog.yaml) says which image each name means for each HeimdallOS version. Every image is pinned by digest, and the entries for a released version never change. HeimdallOS does not build extensions yet, so the catalog lists extensions from [siderolabs/extensions](https://github.com/siderolabs/extensions) and overlays from [siderolabs/sbc-raspberrypi](https://github.com/siderolabs/sbc-raspberrypi) that contain no kernel modules. The HeimdallOS kernel loads only modules signed with its own key, so extensions with modules join the catalog when HeimdallOS builds them.

## The service

### API

| Method and path | What it does |
|---|---|
| `POST /recipes` | Stores a recipe (YAML or JSON) and returns `{"id": "..."}`. |
| `GET /recipes/<id>` | Returns the canonical form of a stored recipe. |
| `GET /image/<id>/<version>/<kind>` | Returns an image, building it first if needed. `<kind>` is an imager profile such as `iso`, `metal`, `installer`, `aws` or `nocloud`, or `kernel`, `initramfs` or `cmdline`. Query parameters: `arch` (`amd64` by default) and, for the last three kinds, `platform` (`metal` by default). |
| `GET /image/<id>/<version>/<kind>.bundle` | Returns the Sigstore bundle that signs the image. |
| `GET /pxe/<id>/<version>` | Returns an iPXE script that boots the kernel and initramfs of the recipe. |
| `GET /v2/installer/<id>/manifests/<version>` | Serves the installer as an OCI image, so `talosctl upgrade --image <host>/installer/<id>:<version>` works. |
| `GET /healthz`, `GET /metrics` | Health check and Prometheus metrics. |

```console
$ curl -s -X POST --data-binary @recipe.yaml http://image-builder/recipes
{"id":"5e108888de09be277ac9ce79abb57d3820a59aac76e3bb0b771f7a1b705211b9"}
$ curl -fO -J http://image-builder/image/5e108888de09be277ac9ce79abb57d3820a59aac76e3bb0b771f7a1b705211b9/v1.15.0/iso
```

A request waits for its build up to `--request-wait`; after that it gets `202 Accepted` with `Retry-After` and the build goes on. Requests for the same image share one build.

### How builds run

With `--builder=kubernetes`, each build is a Job in the namespace of the service. Its init container runs `ghcr.io/heimdallos/imager:<version>`, pinned by digest, with the recipe resolved into imager flags, so every HeimdallOS version can be built, including those whose imager does not read recipes. Its second container sends the output back to the service over the internal port 8081 with a token that is valid for that build only. The Job gets no service account token and no credentials. If Kubernetes refuses to create the pod of a build Job for two minutes, for example because the namespace quota is exhausted, the build fails with the reason from the Job's events instead of waiting for `--build-timeout`. The service then signs the file, stores it with a `build.json` that records how it was built, and pushes installer images to `--installer-repository`.

With `--builder=docker`, the service runs the imager with `docker run` on its own machine. The end-to-end test uses this mode.

Every build gets `SOURCE_DATE_EPOCH` from the imager image, so the same recipe, version and imager produce the same bytes.

### Signing

`--signing=key` (the default) signs every file and installer image with the cosign key at `--signing-key`; the key password is read from `COSIGN_PASSWORD`. Create the Secret yourself and mount it at `/var/run/image-builder/signing`:

```console
$ cosign generate-key-pair
$ kubectl create secret generic image-builder-signing \
    --from-file=cosign.key --from-literal=cosign.password='<password>'
```

Signatures made with a key are not uploaded to the public transparency log. Verify an ISO and an installer:

```console
$ cosign verify-blob --key cosign.pub --insecure-ignore-tlog \
    --bundle metal-amd64.iso.bundle metal-amd64.iso
$ cosign verify --key cosign.pub --insecure-ignore-tlog \
    image-builder.example.com/installer/<id>:v1.15.0
```

`--signing=keyless` signs with the identity of the environment, such as the OIDC token of a GitHub Actions job, and records the signatures in the public transparency log. `--signing=none` turns signing off, for test instances.

### Secure Boot

Secure Boot images are off by default, and a request for a `secureboot-*` profile answers 400. To enable them, create a Secret with `uki-signing-key.pem`, `uki-signing-cert.pem` and `pcr-signing-key.pem`, the files that the imager reads from `/secureboot`, and start the service with `--secureboot-secret=<name>`. The Secret is mounted only into the imager container of Secure Boot builds. With `--builder=docker`, pass the directory with the same files as `--secureboot-dir`.

### Deploying

[deploy/](deploy/) is a kustomization for a test instance: the service, a registry for installer images inside the namespace, and a Role that lets the service manage Jobs in its own namespace. It keeps recipes and images in an `emptyDir` volume and does not sign. For production, set `--s3-endpoint`, `--s3-bucket` and the `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` variables, and switch to `--signing=key`.

```console
$ kubectl apply -n image-builder -k deploy/
```

The API has no authentication. Keep the service inside your network, or put an authenticating proxy in front of `POST /recipes`.

### Flags

Run `image-builder serve --help` for the full list. The main ones:

| Flag | Default | Meaning |
|---|---|---|
| `--builder` | `kubernetes` | `kubernetes` runs a Job per build, `docker` runs `docker run`. |
| `--installer-repository` | | Repository for built installer images (required). |
| `--installer-arches` | `amd64` | Architectures in an installer index. |
| `--store-dir`, `--s3-endpoint`, `--s3-bucket` | | Where recipes and images are kept. |
| `--signing` | `key` | `key`, `keyless` or `none`. |
| `--max-concurrent-builds` | `2` | Builds that run at the same time. |
| `--build-timeout` | `20m` | Time limit of one build, including the queue. |
| `--request-wait` | `15m` | How long a request waits for a build. |
| `--callback-url`, `--uploader-image` | | Needed by `--builder=kubernetes`: where Jobs upload, and with which image. |
| `--job-cpu`, `--job-memory`, `--job-ephemeral-storage` | `2`, `4Gi`, `10Gi` | Requests and limits of the imager container in a build Job. |

## Image Factory schematics

The service also speaks the API of Sidero's Image Factory, so that a user who addresses images by schematic ID changes only the host name. `POST /schematics` takes a schematic in YAML or JSON and returns the ID that `factory.talos.dev` returns for the same document, together with the ID of the recipe the schematic translates to:

```console
$ curl -s -X POST --data-binary @schematic.yaml http://image-builder/schematics
{"id":"63f3cb71c3db133397dd558a2618e69a59bee9d311046f406386aeeed33e6f32","recipeID":"...","schematic":"customization:\n    ..."}
```

After that, the Image Factory paths work with the schematic ID: `/image/<schematic-id>/<version>/metal-amd64.iso`, `kernel-amd64`, `initramfs-amd64.xz`, `cmdline-metal-amd64`, `installer-amd64.tar`, disk images such as `metal-amd64.raw.zst`, `/pxe/<schematic-id>/<version>/metal-amd64`, and the installer images `installer/<schematic-id>:<version>` and `metal-installer/<schematic-id>:<version>`. `GET /schematics/<id>/recipe` and `GET /recipes/<id>/schematics` show the mapping between the two IDs.

Official extension names such as `siderolabs/iscsi-tools` map to the catalog, and a schematic with an extension that the catalog lacks is refused with the list of extensions it has. An embedded machine configuration, the choice of bootloader and Secure Boot key enrolment options have no equivalent in a recipe and are refused with a message that says what to use instead. `--image-factory-api=false` turns the layer off.

`image-builder factory migrate` prints the recipe and the installer reference that replace a schematic for a HeimdallOS version:

```console
$ image-builder factory migrate 63f3cb71c3db133397dd558a2618e69a59bee9d311046f406386aeeed33e6f32 \
    --version v1.15.0-heimdall.2 --image-builder images.example.com
```

The design, the list of supported paths and fields, and what we read of the Image Factory are in [docs/design/0002-image-factory-compat.md](docs/design/0002-image-factory-compat.md).

## Development

Tests and linters run in CI and in a pod of the test cluster, not on a laptop:

```console
$ go test -race ./... && (cd recipe && go test -race ./...)
$ golangci-lint run ./... && (cd recipe && golangci-lint run -c ../.golangci.yml ./...)
```

## How this code was written

The recipe core of image-builder was written in a clean room, from scratch, under the Apache License 2.0. Its authors did not open, read or search the code of `siderolabs/image-factory`, nor Sidero's documentation of the Image Factory and its schematics. The design comes from the requirements in [HeimdallOS/heimdall#66](https://github.com/HeimdallOS/heimdall/issues/66) and from the HeimdallOS imager (`cmd/installer` and `pkg/imager` in [HeimdallOS/heimdall](https://github.com/HeimdallOS/heimdall)), whose code belongs to the project. Where the service has to behave like an existing tool, it follows public specifications: the OCI distribution specification for the installer endpoint and the iPXE scripting language for network boot.

The Image Factory compatibility layer in `internal/factory` is separate from the core. For it, its authors read the API description (`docs/api.md`) and the schematic data model (`pkg/schematic/schematic.go`) of `siderolabs/image-factory`, which are under the Mozilla Public License 2.0, because a schematic ID is the hash of that data model's encoding. `internal/factory/schematic/schematic.go` follows the data model and keeps the MPL-2.0 notice; the rest of the layer is new code under Apache-2.0.

## License

Apache License 2.0, see [LICENSE](LICENSE), except `internal/factory/schematic/schematic.go`, which is under the Mozilla Public License 2.0 as its header says. The extension and overlay images listed in the catalog are separate works under their own licenses. Talos is a trademark of Sidero Labs, Inc.; this project is not affiliated with Sidero Labs.
