# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/kwoi ./cmd/kwoi

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/kwoi /usr/local/bin/kwoi
USER 65532:65532
ENV KWOI_DATA_DIR=/tmp/kwoi
EXPOSE 6443
ENTRYPOINT ["/usr/local/bin/kwoi"]
CMD ["serve", "--listen", ":6443"]
