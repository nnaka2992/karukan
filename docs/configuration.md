# Configuration

karukan reads its settings from environment variables only. A variable set to an empty string counts as not set.

| Variable | Required | Description |
| --- | --- | --- |
| `KARUKAN_DATABASE_URL` | Yes | The PostgreSQL database of karukan, as a connection string. |
| `KARUKAN_PORT` | Yes | The TCP port of the API, from 1 to 65535, on every network interface. |
| `KARUKAN_MAX_OPERATIONS` | No | The most operations in one request to `POST /projects/{project}/changes`, 1 or more. The default is 100. |
| `KARUKAN_TLS_CERT_FILE` | No | The certificate chain of the server, in PEM. With `KARUKAN_TLS_KEY_FILE`, karukan serves HTTPS instead of HTTP. |
| `KARUKAN_TLS_KEY_FILE` | No | The private key of the certificate, in PEM. Set both files or neither. |
| `KARUKAN_TLS_CLIENT_CA_FILE` | No | CA certificates, in PEM. Every client then needs a certificate that one of them signed. It needs the two files above. |
| `KARUKAN_ALLOWED_HOSTS` | No | Over HTTP, the host names that clients reach karukan by, separated by commas, such as `karukan,karukan.ns.svc`. A leading dot also allows the names under it, as in `.example.com`. Behind a proxy, list the name that the proxy sends. IP addresses, `localhost`, and names under `.localhost` always work. Any other `Host` gets a `403` in plain text, so a web page cannot reach karukan through DNS rebinding. Over HTTPS, any `Host` works. |

When a setting is missing or invalid, or a TLS file cannot be loaded, karukan exits with status 1 and logs the reason.

## Database connection

`KARUKAN_DATABASE_URL` takes a URL or a keyword/value string, as [pgx](https://pkg.go.dev/github.com/jackc/pgx/v5/pgconn#ParseConfig) reads them:

```text
postgres://karukan:secret@db.example.com:5432/karukan?sslmode=verify-full
```

Use a role that is a member of `karukan_service` and owns nothing, as in [Create the roles](deployment.md#create-the-roles). The [parameters of pgxpool](https://pkg.go.dev/github.com/jackc/pgx/v5/pgxpool#ParseConfig) tune the pool. For example, `pool_max_conns` sets the most connections, by default the greater of 4 and the number of CPUs. karukan starts without PostgreSQL, and answers `503` until it can connect. It has no health-check endpoint.

## TLS

With `KARUKAN_TLS_CERT_FILE` and `KARUKAN_TLS_KEY_FILE`, karukan serves HTTPS on `KARUKAN_PORT`, with TLS 1.2 or later, HTTP/2, and HTTP/1.1. A client that sends plain HTTP gets a `400` response in plain text.

With `KARUKAN_TLS_CLIENT_CA_FILE` as well, a client needs a certificate for client authentication, valid now, that a CA in the file signed. Otherwise the TLS handshake fails. Every client with such a certificate can call every route:

```sh
curl --cacert server-ca.crt --cert client.crt --key client.key https://karukan.example.com:8443/wip
```

At a TLS handshake, at most once a second, karukan reads the files again and loads those whose contents changed. So renewed files apply to new connections within about a second, without a restart. Connections that are already open stay open. karukan checks no CRL and no OCSP.

While a changed file cannot be loaded, karukan keeps the last file that it loaded, and logs the error. So a CA removed from the file keeps working until a file that loads replaces it, or karukan restarts.

## Timeouts

| What | Limit | When the limit is exceeded |
| --- | --- | --- |
| One SQL statement | 30 seconds | The request gets `503`. |
| A transaction that stays idle while karukan holds it | 30 seconds | The request fails. |
| Reading the headers of a request | 10 seconds | The request fails. |
| Reading a whole request, with its body | 60 seconds | The request fails. |
| Writing a response, from the end of the request's headers | 60 seconds | The connection closes without a response. |

These limits replace `statement_timeout` and `idle_in_transaction_session_timeout` in the connection string, and cannot be configured.

## Shutdown

On SIGTERM or SIGINT, karukan stops accepting connections and waits up to 30 seconds for the requests in progress. It exits with status 0, or with status 1 when requests are still running after 30 seconds.

## Logs

karukan writes JSON lines to standard error:

| Event | Level | `msg` |
| --- | --- | --- |
| A write fails with `500` or `503`. | `ERROR` | `call failed` |
| A read fails with `500` or `503`. | `ERROR` | `read failed` |
| A changed TLS file cannot be loaded. Each failure is logged once. | `ERROR` | `a TLS file changed and cannot be loaded; the last one loaded stays in use` |
| A connection fails the TLS handshake. | `WARN` | Starts with `http: TLS handshake error` |
| karukan stops on an error. | `ERROR` | `karukan stopped` |

karukan logs nothing else.
