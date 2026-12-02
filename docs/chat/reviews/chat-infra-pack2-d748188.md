# Packaging follow-up review of `d748188`

**ACCEPTED.** The regular-file and executable assertions now run as independent commands under `set -eu`, so either failure stops the stage. The change is confined to those checks. Review was by inspection. [Dockerfile](../../../Dockerfile#L45-L64)
