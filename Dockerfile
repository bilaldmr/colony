# The colony CLI for Kubernetes (deploy/helm/colony): the colony pod and the
# install job run it. On a host, use the static binary (make linux).
# Built on the build machine for the target platform (no emulation): the
# runtime stage only copies the binary.
FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build
ENV GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION" -o /colony ./cmd/colony

FROM alpine:3.25.1
COPY --from=build /colony /usr/local/bin/colony
ENTRYPOINT []
CMD ["colony", "version"]
