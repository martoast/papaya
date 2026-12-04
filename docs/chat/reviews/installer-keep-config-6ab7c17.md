# Installer config preservation · 6ab7c17

**CHANGES REQUESTED.**

- **BLOCKING:** Docker inspection errors are swallowed before the old container is removed. The replacement hardcodes the state volume and launch options. Preserve the actual mount and configuration or refuse unsupported installs, distinguish confirmed absence from inspection failure, and retain a recoverable old container if replacement fails. Test inspection failure, a custom mount and a failed replacement. [Installer](../../../site/install.sh#L117)
- **BLOCKING:** Newline-delimited inspection cannot preserve multiline environment values. Preserve them losslessly or refuse unsupported values before replacement. Copy explicitly supported settings and exclude `TS_AUTHKEY`. An upgrade depends on verified retained identity state. Fresh enrollment needs explicit operator input. Test a multiline value and verify the bootstrap key stays out of the replacement. [Installer](../../../site/install.sh#L119)
- **SHOULD:** Keep the plist and systemd unit byte-for-byte. Put new optional defaults in the application. Confirm the service points to the binary being replaced, and cover first install and upgrade on Linux. [Installer](../../../site/install.sh#L130)

Source review only. Docker test was not run.
