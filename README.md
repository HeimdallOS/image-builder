# image-builder

Builds HeimdallOS boot images from image recipes: small YAML files that list system extensions, kernel arguments, a board overlay and META values without naming a HeimdallOS version. The SHA-256 hash of a recipe's canonical form is its ID, and the same ID with another version gives the matching image for that version, so a node keeps its extensions across upgrades.

The design is in [docs/design/0001-image-recipes.md](docs/design/0001-image-recipes.md). The service and the recipe library are being written; this README describes them as they land.

## How this code was written

image-builder was written in a clean room, from scratch, under the Apache License 2.0. Its authors did not open, read or search the code of `siderolabs/image-factory`, nor Sidero's documentation of the Image Factory and its schematics. The design comes from the requirements in [HeimdallOS/heimdall#66](https://github.com/HeimdallOS/heimdall/issues/66) and from the HeimdallOS imager (`cmd/installer` and `pkg/imager` in [HeimdallOS/heimdall](https://github.com/HeimdallOS/heimdall)), whose code belongs to the project. Where the service has to behave like an existing tool, it follows public specifications: the OCI distribution specification for the installer endpoint and the iPXE scripting language for network boot.

## License

Apache License 2.0, see [LICENSE](LICENSE). Talos is a trademark of Sidero Labs, Inc.; this project is not affiliated with Sidero Labs.
