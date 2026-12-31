ARG builder_image
# Build the manager binary
FROM ${builder_image} as builder

ARG goproxy=https://goproxy.cn,direct
ENV GOPROXY ${goproxy}

WORKDIR /workspace

COPY api/go.mod api/go.mod
COPY api/go.sum api/go.sum
COPY go.mod go.mod
COPY go.sum go.sum

# Cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Copy the go source
COPY ./ ./

RUN ./hack/assemble-capkk-project.sh /workspace/_capkk_project

ARG ldflags
ARG build_tags

# Cache the go build into the the Go’s compiler cache folder so we take benefits of compiler caching across docker build calls
RUN --mount=type=cache,target=/root/.cache/go-build \
  --mount=type=cache,target=/go/pkg/mod \
  CGO_ENABLED=0 go build -trimpath -tags "${build_tags}" -ldflags "${ldflags}" -o kk cmd/kk/kubekey.go

FROM alpine:3.19.0

WORKDIR /kubekey

# install tool
RUN apk update && apk add bash && apk add curl && apk add openssl && apk add sudo
RUN curl -fsSL -o get_helm.sh https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 && \
     chmod 700 get_helm.sh && \
     ./get_helm.sh

ARG TARGETARCH
ARG KUBECTL_VERSION=v1.36.2
RUN set -eu; \
    url="https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl"; \
    curl --proto '=https' --tlsv1.2 -fsSL "$url" -o /tmp/kubectl; \
    curl --proto '=https' --tlsv1.2 -fsSL "$url.sha256" -o /tmp/kubectl.sha256; \
    printf '%s  %s\n' "$(cat /tmp/kubectl.sha256)" /tmp/kubectl | sha256sum -c -; \
    install -m 0755 /tmp/kubectl /usr/local/bin/kubectl; \
    rm /tmp/kubectl /tmp/kubectl.sha256

COPY --from=ghcr.io/oras-project/oras:v1.1.0 /bin/oras /usr/local/bin/oras
COPY --from=builder /workspace/kk /usr/local/bin/kk
COPY --from=builder /workspace/_capkk_project /capkk/project

ENTRYPOINT ["sh"]
