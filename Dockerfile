FROM --platform=$TARGETPLATFORM gcr.io/distroless/static-debian13:nonroot

ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/external-dns-stackit-webhook /external-dns-stackit-webhook

USER nonroot:nonroot

ENTRYPOINT ["/external-dns-stackit-webhook"]
