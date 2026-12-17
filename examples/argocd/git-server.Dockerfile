# Minimal git daemon image for the e2e Git server (alpine/git lacks git-daemon).
FROM alpine:3.21
RUN apk add --no-cache git git-daemon
