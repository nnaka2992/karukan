# Connect an AI agent

karukan serves AI agents over the [Model Context Protocol](https://modelcontextprotocol.io) (MCP), on the API's port, with the same TLS. `/mcp` has the tools that read and the tools that write, whose every write is checked against the rules, as in the API. `/mcp/readonly` has only the tools that read, for an agent that should only read.

The endpoints take Streamable HTTP and keep no sessions. They speak the protocol of 2026-07-28, and answer the clients of 2025-11-25 and earlier, back to 2024-11-05, which begin with `initialize`.

## Claude Code

Pick one of three ways. In the first two, `claude mcp add` adds karukan to the current project: add `--scope user` for all your projects, or `--scope project` to share it in the project's `.mcp.json`.

### Over HTTP

```sh
claude mcp add --transport http karukan https://karukan.example.com:8443/mcp
```

When a private CA signed karukan's certificate, start Claude Code with `NODE_EXTRA_CA_CERTS=/path/to/server-ca.crt` in its environment. To connect with a client certificate, for [mutual TLS](deployment.md#restrict-who-can-connect), use the relay.

### Through the relay

`karukan mcp` is an MCP server on stdio that sends each message to the endpoint, with a client certificate when you give it one, and each answer back. It reads the client certificate and key again when they change, so a renewed certificate needs no restart. Install it with Go, at the version in `go.mod` or later, and add it:

```sh
go install github.com/nnaka2992/karukan@latest
claude mcp add --env KARUKAN_MCP_URL=https://karukan.example.com:8443/mcp \
	--env KARUKAN_MCP_CERT_FILE=/path/to/client.crt --env KARUKAN_MCP_KEY_FILE=/path/to/client.key \
	--env KARUKAN_MCP_CA_FILE=/path/to/server-ca.crt --transport stdio karukan -- karukan mcp
```

`KARUKAN_MCP_URL`, the endpoint, is required. `KARUKAN_MCP_CERT_FILE` and `KARUKAN_MCP_KEY_FILE`, the client certificate and its key in PEM, go together. `KARUKAN_MCP_CA_FILE` holds the CA certificates, in PEM, that the server's certificate is checked against; without it, the system's. The files need an HTTPS URL. A variable set to an empty string counts as not set.

### As a plugin

This repository is a plugin marketplace. Its plugin, `karukan`, runs the relay, so install the binary first, as above. Then:

```sh
claude plugin marketplace add nnaka2992/karukan
claude plugin install karukan@karukan --config url=https://karukan.example.com:8443/mcp
```

Set the files, as absolute paths, with more `--config` options: `cert_file`, `key_file` and `ca_file`. In Claude Code, `/plugin marketplace add nnaka2992/karukan` and `/plugin install karukan@karukan` do the same and ask for the options, and `/plugin configure karukan@karukan` changes them.

## Other clients

A client that speaks Streamable HTTP can use the endpoint's URL. A client that starts a command can run `karukan mcp`, with the variables above in its environment. karukan refuses (`403`) a request with an `Origin` header, which browsers send, so a client in a web page cannot connect.
