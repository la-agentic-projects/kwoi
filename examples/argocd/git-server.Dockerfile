# Minimal image for the e2e Git server: git daemon (git://, Argo CD) and busybox httpd running
# git http-backend as CGI (smart HTTP, Flux). alpine/git lacks git-daemon.
FROM alpine:3.21
RUN apk add --no-cache git git-daemon busybox-extras
