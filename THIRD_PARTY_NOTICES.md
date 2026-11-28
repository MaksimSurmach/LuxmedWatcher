# Third-party notices

- **Azeret Mono** font files in `tools/miniapp/web/fonts/` are distributed under the [SIL Open Font License 1.1](tools/miniapp/web/fonts/OFL.txt).
- **Playwright** provides the [Chromium seccomp profile](deploy/homelab/chromium-seccomp.json), copied from its [Docker distribution](https://github.com/microsoft/playwright/blob/v1.65.1/utils/docker/seccomp_profile.json). The profile is licensed under [Apache 2.0](deploy/homelab/LICENSE.playwright).
- **noVNC** viewer and vendor modules are installed from the browser worker's [npm dependencies](tools/browser-session/package.json). Source and license files are in the [noVNC project](https://github.com/novnc/noVNC/tree/v1.7.0).

The watcher and Mini App images include the project and Go dependency license files under `/usr/share/licenses/luxmed-watcher/`. The Mini App image also includes the noVNC license and attribution files there.
