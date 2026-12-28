<?php

/**
 * @file
 * Colony drop-in for Drupal. Required from the end of settings.php:
 *
 *   require '/etc/colony/colony.settings.php';
 *
 * Picks the site from the request host (registry database `colony`) and sets
 * databases, salt, file paths, trusted hosts and reverse-proxy settings.
 * Runs in settings.php's scope.
 *
 * Run as `php colony.settings.php hosts`, it prints the primary hosts of the
 * codebase's active sites (the cron loop uses it).
 *
 * Secret, user, database and status names match internal/kernel/names.go.
 * The logic is in functions (tests/ covers them); the glue at the end only
 * calls them with the real environment.
 */

if (!function_exists('colony_main')) {

  /** Mirrors kernel.NormalizeHost in Go. Returns '' for an invalid host. */
  function colony_normalize_host(string $host): string {
    $h = strtolower(trim($host));
    $h = (string) preg_replace('/:\d+$/', '', $h);
    if (str_ends_with($h, '.')) {
      $h = substr($h, 0, -1);
    }
    if ($h === '' || strlen($h) > 253) {
      return '';
    }
    foreach (explode('.', $h) as $label) {
      if (preg_match('/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/D', $label) !== 1) {
        return '';
      }
    }
    return $h;
  }

  /**
   * The string values of $values, in order; anything else is dropped.
   *
   * @param array<mixed> $values
   * @return list<string>
   */
  function colony_strings(array $values): array {
    $out = [];
    foreach ($values as $v) {
      if (is_string($v) || is_int($v)) {
        $out[] = (string) $v;
      }
    }
    return $out;
  }

  /** Site name serving $host in $codebase, or null. CLI also serves installing sites. */
  function colony_lookup(PDO $pdo, string $host, string $codebase, bool $cli): ?string {
    $statuses = $cli ? ['active', 'installing'] : ['active'];
    $in = implode(',', array_fill(0, count($statuses), '?'));
    $st = $pdo->prepare("SELECT s.name FROM domains d JOIN sites s ON s.name = d.site WHERE d.host = ? AND s.codebase = ? AND s.status IN ($in)");
    $st->execute(array_merge([$host, $codebase], $statuses));
    $name = $st->fetchColumn();
    return is_string($name) ? $name : NULL;
  }

  /**
   * Primary hosts of the active sites of a codebase.
   *
   * @return list<string>
   */
  function colony_hosts(PDO $pdo, string $codebase): array {
    $st = $pdo->prepare("SELECT d.host FROM domains d JOIN sites s ON s.name = d.site WHERE s.codebase = ? AND s.status = 'active' AND d.is_primary = 1 ORDER BY d.host");
    $st->execute([$codebase]);
    return colony_strings($st->fetchAll(PDO::FETCH_COLUMN));
  }

  /**
   * All hosts of a site.
   *
   * @return list<string>
   */
  function colony_domains(PDO $pdo, string $site): array {
    $st = $pdo->prepare('SELECT host FROM domains WHERE site = ? ORDER BY host');
    $st->execute([$site]);
    return colony_strings($st->fetchAll(PDO::FETCH_COLUMN));
  }

  /**
   * Trusted host patterns; an optional trailing dot is accepted (Symfony
   * keeps it).
   *
   * @param list<string> $hosts
   * @return list<string>
   */
  function colony_trusted_hosts(array $hosts): array {
    return array_map(fn(string $h): string => '^' . preg_quote($h, '/') . '\.?$', $hosts);
  }

  /** Directory of the mounted secrets (Swarm secrets or Kubernetes Secrets). */
  function colony_secrets_dir(): string {
    $dir = getenv('COLONY_SECRETS_DIR');
    return is_string($dir) && $dir !== '' ? $dir : '/run/secrets';
  }

  /** Secret file contents without the trailing newline; throws if missing or empty. */
  function colony_secret(string $name): string {
    $v = @file_get_contents(colony_secrets_dir() . "/$name");
    $v = $v === FALSE ? '' : rtrim($v, "\r\n");
    if ($v === '') {
      throw new RuntimeException("Colony secret $name is missing or empty.");
    }
    return $v;
  }

  /**
   * The site this request serves, once colony_main has picked it ('' before).
   * Passing $set records it.
   */
  function colony_site(?string $set = NULL): string {
    static $site = '';
    if ($set !== NULL) {
      $site = $set;
    }
    return is_string($site) ? $site : '';
  }

  /**
   * Application secret NAME (colony secret set) of the current site, falling
   * back to the codebase-wide one; NULL if neither is set. Use it in
   * settings.php ($config['…'] = colony_app_secret('…')) instead of keeping
   * credentials in files, the database or exported config.
   */
  function colony_app_secret(string $name): ?string {
    $site = colony_site();
    foreach ($site === '' ? ['_'] : [$site, '_'] as $scope) {
      $v = @file_get_contents(colony_secrets_dir() . "/colony_app.$scope.$name");
      if ($v !== FALSE) {
        return $v;
      }
    }
    return NULL;
  }

  /** PDO driver of the colony database: 'mysql' (MariaDB) or 'pgsql' (PostgreSQL). */
  function colony_db_driver(): string {
    return getenv('COLONY_DB_DRIVER') === 'pgsql' ? 'pgsql' : 'mysql';
  }

  /**
   * Database host and port: COLONY_DB_HOST (db) and COLONY_DB_PORT (the
   * engine's).
   *
   * @return array{string, string}
   */
  function colony_db_address(): array {
    $host = getenv('COLONY_DB_HOST');
    $port = getenv('COLONY_DB_PORT');
    return [
      is_string($host) && $host !== '' ? $host : 'db',
      is_string($port) && $port !== '' ? $port : (colony_db_driver() === 'pgsql' ? '5432' : '3306'),
    ];
  }

  /**
   * PDO options that verify a MariaDB/MySQL server's certificate against
   * COLONY_DB_CA, set for a managed database with a CA bundle. PostgreSQL
   * needs none: libpq reads PGSSLMODE and PGSSLROOTCERT.
   *
   * @return array<int, string|bool>
   */
  function colony_mysql_tls(): array {
    $ca = getenv('COLONY_DB_CA');
    if (colony_db_driver() === 'pgsql' || !is_string($ca) || $ca === '') {
      return [];
    }
    // Pdo\Mysql since PHP 8.4; PHP 8.5 deprecates the PDO::MYSQL_ATTR_*
    // names.
    $prefix = defined('Pdo\Mysql::ATTR_SSL_CA') ? 'Pdo\Mysql::ATTR_' : 'PDO::MYSQL_ATTR_';
    return [constant($prefix . 'SSL_CA') => $ca, constant($prefix . 'SSL_VERIFY_SERVER_CERT') => TRUE];
  }

  /**
   * Registry connection. DSN and password never leave this function: every
   * failure, a missing password included, is the same PDOException, which
   * callers turn into "Registry unavailable".
   */
  function colony_registry(): PDO {
    [$host, $port] = colony_db_address();
    try {
      $pass = colony_secret('colony_registry_ro');
    }
    catch (RuntimeException $e) {
      throw new PDOException('Registry connection failed.');
    }
    $dsn = colony_db_driver() === 'pgsql'
      ? "pgsql:host=$host;port=$port;dbname=colony"
      : "mysql:host=$host;port=$port;dbname=colony;charset=utf8mb4";
    try {
      return new PDO($dsn, 'colony_ro', $pass, [PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION] + colony_mysql_tls());
    }
    catch (PDOException $e) {
      throw new PDOException('Registry connection failed.');
    }
  }

  /**
   * `php colony.settings.php hosts`: prints the primary hosts of the active
   * sites of COLONY_CODEBASE, one per line. Returns the exit code.
   *
   * @param array<mixed> $argv
   * @param callable(): PDO $registry
   * @param resource $out
   * @param resource $err
   */
  function colony_hosts_command(array $argv, callable $registry, $out, $err): int {
    if (($argv[1] ?? '') !== 'hosts') {
      fwrite($err, "Usage: php colony.settings.php hosts\n");
      return 2;
    }
    $cb = getenv('COLONY_CODEBASE');
    try {
      foreach (colony_hosts($registry(), is_string($cb) ? $cb : '') as $h) {
        fwrite($out, "$h\n");
      }
    }
    catch (PDOException $e) {
      fwrite($err, "Registry unavailable.\n");
      return 1;
    }
    return 0;
  }

  /**
   * Ends a web request with a plain-text response. Only colony_main's callers
   * use it; tests pass their own.
   *
   * @codeCoverageIgnore Ends the process; tests/GlueTest runs it in a subprocess.
   */
  function colony_respond(int $status, string $body): never {
    http_response_code($status);
    header('Content-Type: text/plain');
    echo $body;
    exit;
  }

  /**
   * Picks the site for this request and fills $databases, $settings and
   * $config.
   * Web requests that cannot be served end through $respond (404, 503,
   * health check); on the CLI they throw instead.
   *
   * @param array<mixed> $server $_SERVER
   * @param array<mixed> $databases
   * @param array<mixed> $settings
   * @param array<mixed> $config
   * @param callable(): PDO $registry
   * @param callable(int, string): never $respond
   */
  function colony_main(bool $cli, array $server, array &$databases, array &$settings, array &$config, bool $apcu, callable $registry, callable $respond): void {
    $uri = $server['REQUEST_URI'] ?? '';
    if (!$cli && parse_url(is_string($uri) ? $uri : '', PHP_URL_PATH) === '/_colony/health') {
      $respond(200, "ok\n");
    }

    $cb = getenv('COLONY_CODEBASE');
    if (!is_string($cb) || $cb === '') {
      throw new RuntimeException('COLONY_CODEBASE is required');
    }
    $rawHost = $server['HTTP_HOST'] ?? '';
    $host = colony_normalize_host(is_string($rawHost) ? $rawHost : '');
    $site = NULL;
    $domains = NULL;

    $unavailable = function () use ($cli, $respond): never {
      if ($cli) {
        throw new RuntimeException('Colony registry unavailable.');
      }
      $respond(503, "Registry unavailable.\n");
    };

    if ($host !== '') {
      $key = "colony:$cb:$host:" . ($cli ? '1' : '0');
      $hit = FALSE;
      $cached = $apcu ? apcu_fetch($key, $hit) : FALSE;
      if ($hit === TRUE) {
        $site = is_string($cached) && $cached !== '' ? $cached : NULL;
        $fromCache = apcu_fetch("$key:domains");
        $domains = is_array($fromCache) ? colony_strings($fromCache) : NULL;
      }
      else {
        try {
          $pdo = $registry();
          $site = colony_lookup($pdo, $host, $cb, $cli);
          $domains = $site === NULL ? [] : colony_domains($pdo, $site);
          unset($pdo);
        }
        catch (PDOException $e) {
          $unavailable();
        }
        if ($apcu) {
          // The "not found" marker is the empty string. Domains are cached
          // with the name.
          apcu_store($key, $site ?? '', 30);
          if ($site !== NULL) {
            apcu_store("$key:domains", $domains, 30);
          }
        }
      }
    }

    if ($site === NULL) {
      if ($cli) {
        throw new RuntimeException('Unknown site.');
      }
      $respond(404, "Unknown site.\n");
    }

    if ($domains === NULL) {
      try {
        $domains = colony_domains($registry(), $site);
      }
      catch (PDOException $e) {
        $unavailable();
      }
    }

    colony_site($site);
    [$dbHost, $dbPort] = colony_db_address();
    $db = [
      'database' => 'site_' . str_replace('-', '_', $site),
      'username' => 'cb_' . str_replace('-', '_', $cb),
      'password' => colony_secret("colony_cb_{$cb}_db"),
      'host' => $dbHost,
      'port' => $dbPort,
      'prefix' => '',
    ];
    if (colony_db_driver() === 'pgsql') {
      $db['driver'] = 'pgsql';
    }
    else {
      if (($tls = colony_mysql_tls()) !== []) {
        $db['pdo'] = $tls;
      }
      $db += [
        'driver' => 'mysql',
        'charset' => 'utf8mb4',
        'collation' => 'utf8mb4_general_ci',
        'init_commands' => [
          'isolation_level' => 'SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED',
        ],
      ];
    }
    // Other targets of settings.php (replicas) are kept.
    $targets = $databases['default'] ?? [];
    $databases['default'] = ['default' => $db] + (is_array($targets) ? $targets : []);

    $settings['hash_salt'] = hash('sha256', colony_secret("colony_cb_{$cb}_salt") . $site);
    // Files live in sites/default/files/<site>, but their URLs are
    // /sites/default/files/... for every site: Traefik rewrites them to the
    // site's directory. Content then does not carry the site name, so a clone
    // or a promoted copy serves its own files. Drupal makes the URL relative
    // when the host is the request's.
    $settings['file_public_path'] = "sites/default/files/$site";
    $settings['file_public_base_url'] = "https://$host/sites/default/files";
    $settings['file_private_path'] = "/var/www/private/$site";
    // On the host, beside the site's files; outside Colony (no
    // COLONY_TEMP_DIR), the container's /tmp.
    $tmp = getenv('COLONY_TEMP_DIR');
    $settings['file_temp_path'] = is_string($tmp) && $tmp !== '' ? "$tmp/$site" : '/tmp';
    // Core keeps interface translations in sites/default/files/translations:
    // the codebase's directory, shared by all its sites. Keep them per site.
    $locale = $config['locale.settings'] ?? [];
    $locale = is_array($locale) ? $locale : [];
    $translation = $locale['translation'] ?? [];
    $locale['translation'] = ['path' => "sites/default/files/$site/translations"] + (is_array($translation) ? $translation : []);
    $config['locale.settings'] = $locale;
    // Drush deploy imports from the image's committed config, beside the
    // docroot (the containers start there); images without it use colony
    // deploy --skip-config. The installer needs the directory to exist: without
    // one in the image it is the site's own, in its private files.
    if (!isset($settings['config_sync_directory'])) {
      $sync = is_dir('../config/sync') ? '../config/sync' : "/var/www/private/$site/config";
      @mkdir($sync, 0770, TRUE);
      $settings['config_sync_directory'] = $sync;
    }

    $settings['trusted_host_patterns'] = colony_trusted_hosts($domains);

    // Traefik reaches the container over the cluster network: believe
    // forwarded headers from private addresses only.
    $settings['reverse_proxy'] = TRUE;
    // A CDN in front (colony init --trusted-proxy) is believed too, so the
    // visitor's address, not the CDN's, reaches flood control and logs.
    $settings['reverse_proxy_addresses'] = array_merge(
      ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '127.0.0.1'],
      array_filter(explode(',', (string) getenv('COLONY_TRUSTED_PROXIES')), static fn (string $p): bool => $p !== ''),
    );
    // Traefik sets X-Forwarded-*, not Forwarded: trust only the former, or a
    // client-sent Forwarded header would pass through. Symfony's
    // HEADER_X_FORWARDED_FOR | _HOST | _PROTO | _PORT.
    $settings['reverse_proxy_trusted_headers'] = 2 | 4 | 8 | 16;

    $settings['update_free_access'] = FALSE;
  }

}

if (defined('COLONY_NO_BOOT')) {
  return;
}

// @codeCoverageIgnoreStart
// Glue: the real environment. tests/GlueTest runs it in subprocesses.
$_colony_argv = $_SERVER['argv'] ?? [];
if (PHP_SAPI === 'cli' && is_array($_colony_argv) && is_string($_colony_argv[0] ?? NULL) && realpath($_colony_argv[0]) === __FILE__) {
  exit(colony_hosts_command($_colony_argv, 'colony_registry', STDOUT, STDERR));
}
unset($_colony_argv);
if (!isset($databases) || !is_array($databases)) {
  $databases = [];
}
if (!isset($settings) || !is_array($settings)) {
  $settings = [];
}
if (!isset($config) || !is_array($config)) {
  $config = [];
}
colony_main(PHP_SAPI === 'cli', $_SERVER, $databases, $settings, $config,
  function_exists('apcu_enabled') && apcu_enabled(), 'colony_registry', 'colony_respond');
// @codeCoverageIgnoreEnd
