# syntax=docker/dockerfile:1

# Build a static Shelton binary, then run it on a distroless base. The image
# intentionally has no shell or package manager: use the host binary (or the
# SSH backend) for coding workflows that need `terminal`. See docs/release.md.
FROM golang:1.25-bookworm AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
ENV CGO_ENABLED=0
RUN go build -buildvcs=false -trimpath \
        -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
        -o /out/shelton ./cmd/shelton \
    && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/shelton /usr/local/bin/shelton
COPY --from=build --chown=65532:65532 /out/data /data

ENV SHELTON_HOME=/data
VOLUME ["/data"]
STOPSIGNAL SIGTERM
ENTRYPOINT ["/usr/local/bin/shelton"]
CMD ["serve"]
