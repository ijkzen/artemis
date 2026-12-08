# Paired clients may browse server directories

**Status:** accepted (2026-12-08)

Workspace registration works identically for managed-local and remote servers. A paired client may browse every directory readable by the server process, starting at the server user's home directory with an absolute-path jump for direct navigation. The browsing API returns directories and enterable directory symlinks only, never ordinary files or file contents, and uses the existing device authentication and operating-system permissions rather than adding a separate allowlist or opt-in configuration.

Desktop and mobile clients use the same server directory browser for managed-local and remote servers. Every add flow names the selected server and opens the same browser, so a client-local path or native-picker URL is never mistaken for a server path.

## Consequences

Any paired device can enumerate directory names across the server user's readable filesystem. This is consistent with the existing ability to register an arbitrary readable directory as a workspace, but it makes filesystem metadata exposure explicit. Restricting browsing to the home directory, existing workspace roots, or an administrator allowlist was rejected because those choices would not prevent registration of other paths and would add a second, inconsistent authorization model.
