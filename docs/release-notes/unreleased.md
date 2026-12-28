# Imvault, unreleased

Unreleased changes, collected here until the next version is chosen. The file
is renamed to that version when it is released.

You can now connect Imvault from Overlook without copying an API key. Press
**Connect** in Overlook, check what it will be able to read, enter your Imvault
password and choose **Allow**. An account that signs in only through a provider
confirms there instead.

The key Overlook gets can only read. It is listed under **API keys** as
`Overlook` with the address you connected from; revoke it there, or end the
connection in Overlook.

Connecting needs HTTPS, or both apps on the same machine. `IMVAULT_HOME_HTTP=true`
also allows plain HTTP at private IP addresses, unencrypted, and can list names
and other ranges; it is off by default. See [plain HTTP on a home network](../suite.md#plain-http-on-a-home-network).
