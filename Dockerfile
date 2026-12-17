# Root filesystem of the plugin. `make rootfs` exports it into build/plugin/rootfs.
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/d1agnoze/docker-ld-otpl/internal/core.Version=${VERSION}" \
      -o /out/docker-ld-otpl ./cmd/docker-ld-otpl \
 && mkdir -p /out/run/docker/plugins /out/host/etc

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/run /run
COPY --from=build /out/host /host
COPY --from=build /out/docker-ld-otpl /usr/bin/docker-ld-otpl
ENTRYPOINT ["/usr/bin/docker-ld-otpl"]
