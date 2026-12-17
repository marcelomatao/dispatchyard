# The release image, built by GoReleaser (dockers_v2 in .goreleaser.yaml) for
# linux/amd64 and linux/arm64. GoReleaser puts each platform's binary at
# $TARGETPLATFORM/dispatchyard in the build context, so this file does not
# build with a plain `docker build .`.
#
# The base is distroless static: no shell, no package manager, CA certificates
# and time zone data only, pinned by digest (Dependabot keeps it current).
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/dispatchyard /usr/local/bin/dispatchyard

# 65532 is the nonroot user of the distroless image.
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/dispatchyard"]
