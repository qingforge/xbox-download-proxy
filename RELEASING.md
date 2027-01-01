# Release checklist

1. Review the staged source and distribution rights. Verify the MIT + NO CLAUDE 1.0 license and the attribution to [Xbox Download Assistant](https://github.com/skydevil88/XboxDownload) in both guides, NOTICE, the deployment assistant and the image. Never upload LAN configuration, SSH material, router support output, runtime logs or generated customer commands.
2. Change the pinned version together in build.sh, compose.yaml, compose.host.yaml, deploy/install.sh, deploy/routeros.py, tests/multiline.sh, the workflow and documentation. Use a stable tag of the form vMAJOR.MINOR.PATCH.
3. Run the commands in the development section of README.md. Inspect the two image manifests and verify the SHA256SUMS file. The offline HTML assistant is specific to a build. Do not mix archives from separate builds.
4. Push the reviewed main branch. Wait for the read-only verification job to pass before tagging that exact commit. The workflow never gives pull request builds package write access.
5. A tag push in the upstream repository starts publication. The publication job uses the scoped GitHub Actions token to push linux/amd64 and linux/arm64 indexes to ghcr.io/qingforge/xbox-download-proxy and attach two Docker archives, checksums the offline assistant and the combined installation kit to a GitHub Release. Confirm that the account permits package and repository write access for this workflow.
6. Check the first package's visibility separately. Verify an anonymous pull of the versioned image on a clean client, inspect both platforms, then validate the Release checksums independently. If the package is private, its owner must intentionally change its visibility before announcing an anonymous pull command.

See [GitHub Container registry](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry) and [GitHub Actions image publishing](https://docs.github.com/en/actions/tutorials/publish-packages/publish-docker-images).

For image builds, curl's Mozilla CA bundle is pinned in build.sh. When updating it, verify its official publication date and digest, review certificate changes and rebuild both images. Keep the bundle's embedded notice and update NOTICE and keep the original source link.

## Native RouterOS publication

Run `python3 -B deploy/fresh/release.py dist/cacert.pem dist/routeros` in a clean build after build.sh. The target directory must be new. Review the archive and manifest with `(cd dist/routeros && sha256sum --check ROUTEROS-SHA256SUMS)`. Use only stable, monotonically increasing versions matching VERSION and the Git tag. Update the pinned links in RELEASE.md. Never replace assets of an existing release. Test installation and upgrade in a disposable RouterOS guest with an isolated HTTPS fixture, including corruption, failed health checks, and uninstall. Confirm that unrelated DNS records and any non-project objects survive removal.
