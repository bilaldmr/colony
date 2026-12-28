# PHP with what the drop-ins' tests need for full coverage: pcov, APCu,
# pdo_mysql and pdo_pgsql, on the production php.ini as in CI. Used by
# `make php-cover-docker`; CI uses setup-php.
FROM composer:2.11.4 AS composer

FROM php:8.5.14-cli
# Debian's own packages, from the release the php image is built on; a
# pinned Debian version is withdrawn at its next security update.
# hadolint ignore=DL3008
RUN apt-get update && apt-get install -y --no-install-recommends libpq-dev unzip \
    && docker-php-ext-install pdo_mysql pdo_pgsql \
    && pecl install pcov-1.0.12 apcu-5.2.0 && docker-php-ext-enable pcov apcu \
    && printf 'apc.enable_cli=1\npcov.enabled=1\n' > /usr/local/etc/php/conf.d/colony-tests.ini \
    && cp /usr/local/etc/php/php.ini-production /usr/local/etc/php/php.ini \
    && rm -rf /var/lib/apt/lists/*
COPY --from=composer /usr/bin/composer /usr/bin/composer
WORKDIR /src
