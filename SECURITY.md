# Security

## Report a problem

Use [private vulnerability reporting](https://github.com/dayvian-official/jmap/security/advisories/new) on GitHub. Only the maintainers can read it. Please do not open a public issue or pull request.

Tell us which version you use, what an attacker needs (such as a login, or only the ability to send mail), and how to repeat it. A small test is ideal.

## Versions

Until version 1.0, only the newest release gets security fixes.

## What the library does not do

The application that uses the library is responsible for:

- signing in, and limiting how often someone can try
- which accounts and objects a person may use. The library checks the account of every call against the list that `Authenticate` returns
- how much each user can store
- timeouts of the HTTP server, and HTTPS
- cleaning HTML from messages before showing it

A way around one of the limits in `Limits` is a security problem in the library, so please report it.
