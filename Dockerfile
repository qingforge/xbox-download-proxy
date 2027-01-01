FROM scratch
ARG TARGETARCH
ARG VERSION=dev
LABEL org.opencontainers.image.title="Xbox Download Proxy" \
      org.opencontainers.image.source="https://github.com/qingforge/xbox-download-proxy" \
      org.opencontainers.image.licenses="LicenseRef-MITNC-1.0" \
      org.opencontainers.image.description="Download proxy for single or multiple internet connections. Design reference: https://github.com/skydevil88/XboxDownload" \
      org.opencontainers.image.version=$VERSION
COPY --chmod=0555 dist/xbox-download-proxy-${TARGETARCH} /xbox-download-proxy
COPY dist/cacert.pem /etc/ssl/certs/ca-certificates.crt
COPY NOTICE /NOTICE
COPY LICENSE /LICENSE
COPY --chown=65534:65534 state/ /state/
USER 65534:65534
EXPOSE 18080 18443 1053/tcp 1053/udp
ENTRYPOINT ["/xbox-download-proxy"]
