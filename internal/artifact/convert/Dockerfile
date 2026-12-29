FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      libreoffice-writer-nogui libreoffice-calc-nogui libreoffice-impress-nogui libreoffice-draw-nogui poppler-utils webp libheif-examples chromium-headless-shell \
      imagemagick ffmpeg fontconfig \
      fonts-liberation fonts-crosextra-carlito fonts-crosextra-caladea fonts-dejavu-core fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji \
      fonts-inter fonts-roboto-unhinted fonts-open-sans fonts-lato fonts-montserrat fonts-ebgaramond fonts-adobe-sourcesans3 fonts-jetbrains-mono fonts-urw-base35 fonts-comic-neue \
 && rm -rf /var/lib/apt/lists/* /usr/share/doc /usr/share/man
COPY fonts.conf /etc/fonts/local.conf
RUN fc-cache -f
COPY lynk /usr/bin/lynk
USER 65534:65534
ENV HOME=/tmp LYNK_OFFLINE=1
WORKDIR /tmp
ENTRYPOINT ["timeout","-k","5","150","lynk","admin","convert"]
