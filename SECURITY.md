# Security

Please report security problems privately, never in a public issue, pull request or Discord
channel. Email **security@mistysys.com** or use GitHub's private vulnerability reporting on this
repository (Security › Report a vulnerability).

Include what you found, the steps to reproduce it, the version or commit you tested, and the impact
you expect. We will acknowledge the report and keep you informed until it is fixed. Please give us a
reasonable time to ship a fix before you disclose it.

Scope and exclusions are the same as for the
[desktop app](https://github.com/misty-org/misty/blob/main/SECURITY.md).

## Sessions

Every session is bound to a P-256 key its device holds (RFC 9449 DPoP, ES256): each request carries a proof
signed with it, and a token without the key's proof is refused. Access tokens last 5 minutes; refresh tokens
rotate, and a refresh token used twice ends its session. A session ends 30 days after it was last used and 90
days after sign-in. The proofs already seen and the sessions just ended are kept in the API process's memory,
which holds because the API runs as one process; running several API processes needs both moved to a store they
share, such as an unlogged PostgreSQL table.

## Files between a person's devices

A request to a computer, and every part of a file that passes through the server, names one device. Only the sending
device can send a part and only the receiving one can read it, and the server takes both from the session, not from
the request. Another person's transfer looks as if it doesn't exist. Signing a device out ends the transfers it takes
part in. The server keeps no copy, and logs no contents, names or paths. It can see what passes through, because
connections are encrypted only to and from the server.
