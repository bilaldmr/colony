<?php

/**
 * @file
 * Colony drop-in for WordPress. Required from wp-config.php, before
 * wp-settings.php:
 *
 *   require '/etc/colony/colony-wp-config.php';
 *
 * Picks the site from the request host (registry database `colony`) and
 * defines the database settings, keys and salts, URLs, the temporary
 * directory and the site's uploads directory. Runs in wp-config.php's scope.
 *
 * Run as `php colony-wp-config.php hosts`, it prints the primary hosts of the
 * codebase's active sites (the cron loop uses it).
 *
 * Secret, user, database and status names match internal/kernel/names.go.
 * The logic is in functions (tests/ covers them); the glue at the end only
 * calls them with the real environment.
 */

if (!function_exists('colony_wp_main')) {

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
    $out = [];
    foreach ($st->fetchAll(PDO::FETCH_COLUMN) as $h) {
      if (is_string($h)) {
        $out[] = $h;
      }
    }
    return $out;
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
   * The site this request serves, once colony_wp_main has picked it (''
   * before).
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
   * wp-config.php (define('SMTP_PASS', colony_app_secret('SMTP_PASS'))) or a
   * plugin instead of keeping credentials in files or the database.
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

  /**
   * Database host and port: COLONY_DB_HOST (db) and COLONY_DB_PORT (3306).
   * WordPress runs on MariaDB/MySQL only; Colony refuses it on PostgreSQL.
   *
   * @return array{string, string}
   */
  function colony_db_address(): array {
    $host = getenv('COLONY_DB_HOST');
    $port = getenv('COLONY_DB_PORT');
    return [is_string($host) && $host !== '' ? $host : 'db', is_string($port) && $port !== '' ? $port : '3306'];
  }

  /** CA bundle of a managed database (COLONY_DB_CA), or ''. */
  function colony_db_ca(): string {
    $ca = getenv('COLONY_DB_CA');
    return is_string($ca) ? $ca : '';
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
    $opts = [PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION];
    if (($ca = colony_db_ca()) !== '') {
      // Pdo\Mysql since PHP 8.4; PHP 8.5 deprecates the PDO::MYSQL_ATTR_*
      // names.
      $prefix = defined('Pdo\Mysql::ATTR_SSL_CA') ? 'Pdo\Mysql::ATTR_' : 'PDO::MYSQL_ATTR_';
      $opts += [constant($prefix . 'SSL_CA') => $ca, constant($prefix . 'SSL_VERIFY_SERVER_CERT') => TRUE];
    }
    try {
      return new PDO("mysql:host=$host;port=$port;dbname=colony;charset=utf8mb4", 'colony_ro', $pass, $opts);
    }
    catch (PDOException $e) {
      throw new PDOException('Registry connection failed.');
    }
  }

  /**
   * `php colony-wp-config.php hosts`: prints the primary hosts of the active
   * sites of COLONY_CODEBASE, one per line. Returns the exit code.
   *
   * @param array<mixed> $argv
   * @param callable(): PDO $registry
   * @param resource $out
   * @param resource $err
   */
  function colony_hosts_command(array $argv, callable $registry, $out, $err): int {
    if (($argv[1] ?? '') !== 'hosts') {
      fwrite($err, "Usage: php colony-wp-config.php hosts\n");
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
   * Ends a web request with a plain-text response. Only colony_wp_main's
   * callers use it; tests pass their own.
   *
   * @codeCoverageIgnore Ends the process; tests/GlueTest runs it in a subprocess.
   */
  function colony_respond(int $status, string $body): never {
    http_response_code($status);
    header('Content-Type: text/plain');
    echo $body;
    exit;
  }

  /** Whether $ip is in a private range: Traefik reaches the container over the cluster network. */
  function colony_private_ip(string $ip): bool {
    return $ip !== '' && filter_var($ip, FILTER_VALIDATE_IP, FILTER_FLAG_NO_PRIV_RANGE | FILTER_FLAG_NO_RES_RANGE) === FALSE
      && filter_var($ip, FILTER_VALIDATE_IP) !== FALSE;
  }

  /**
   * The upload_dir filter: the site's uploads are wp-content/uploads/<site>
   * on disk, but /wp-content/uploads/... in URLs for every site (Traefik
   * rewrites them to the site's directory), so a clone serves its own files.
   *
   * @param array<mixed> $dir
   * @return array<mixed>
   */
  function colony_upload_dir(array $dir, string $contentDir, string $site, string $host): array {
    $sub = $dir['subdir'] ?? '';
    $sub = is_string($sub) ? $sub : '';
    $base = "$contentDir/uploads/$site";
    $url = "https://$host/wp-content/uploads";
    return ['path' => $base . $sub, 'url' => $url . $sub, 'basedir' => $base, 'baseurl' => $url] + $dir;
  }

  /** wp-content on disk: WP_CONTENT_DIR, or ABSPATH's wp-content ('' before either is defined). */
  function colony_content_dir(): string {
    foreach (['WP_CONTENT_DIR' => '', 'ABSPATH' => 'wp-content'] as $const => $sub) {
      $v = defined($const) ? constant($const) : NULL;
      if (is_string($v)) {
        return $v . $sub;
      }
    }
    return '';
  }

  /**
   * $filters (the global $wp_filter before WordPress loads) with the
   * upload_dir filter of the site added: WordPress picks up hooks registered
   * before it loads (WP_Hook::build_preinitialized_hooks).
   *
   * @return array<mixed>
   */
  function colony_add_upload_filter(mixed $filters, string $site, string $host): array {
    $filters = is_array($filters) ? $filters : [];
    $hook = $filters['upload_dir'] ?? NULL;
    $hook = is_array($hook) ? $hook : [];
    $priority = $hook[10] ?? NULL;
    $priority = is_array($priority) ? $priority : [];
    $priority[] = [
      'function' => static fn(array $dir): array => colony_upload_dir($dir, colony_content_dir(), $site, $host),
      'accepted_args' => 1,
    ];
    $hook[10] = $priority;
    $filters['upload_dir'] = $hook;
    return $filters;
  }

  /**
   * Picks the site for this request and returns what wp-config.php must
   * define: 'constants', 'table_prefix', 'site' and 'host'. Marks a request
   * that came through Traefik over HTTPS as HTTPS in $server. Web requests
   * that cannot be served end through $respond (404, 503, health check); on
   * the CLI they throw instead.
   *
   * @param array<mixed> $server $_SERVER
   * @param callable(): PDO $registry
   * @param callable(int, string): never $respond
   * @return array{constants: array<string, string|bool|int>, table_prefix: string, site: string, host: string}
   */
  function colony_wp_main(bool $cli, array &$server, bool $apcu, callable $registry, callable $respond): array {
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
    if ($host !== '') {
      $key = "colony:$cb:$host:" . ($cli ? '1' : '0');
      $hit = FALSE;
      $cached = $apcu ? apcu_fetch($key, $hit) : FALSE;
      if ($hit === TRUE) {
        $site = is_string($cached) && $cached !== '' ? $cached : NULL;
      }
      else {
        try {
          $site = colony_lookup($registry(), $host, $cb, $cli);
        }
        catch (PDOException $e) {
          if ($cli) {
            throw new RuntimeException('Colony registry unavailable.');
          }
          $respond(503, "Registry unavailable.\n");
        }
        if ($apcu) {
          // The "not found" marker is the empty string.
          apcu_store($key, $site ?? '', 30);
        }
      }
    }
    if ($site === NULL) {
      if ($cli) {
        throw new RuntimeException('Unknown site.');
      }
      $respond(404, "Unknown site.\n");
    }
    colony_site($site);

    // Traefik terminates TLS and talks HTTP to the container: believe its
    // X-Forwarded-Proto from private addresses only.
    $remote = $server['REMOTE_ADDR'] ?? '';
    if (($server['HTTP_X_FORWARDED_PROTO'] ?? '') === 'https' && colony_private_ip(is_string($remote) ? $remote : '')) {
      $server['HTTPS'] = 'on';
    }

    [$dbHost, $dbPort] = colony_db_address();
    $salt = colony_secret("colony_cb_{$cb}_salt");
    $c = [
      'DB_NAME' => 'site_' . str_replace('-', '_', $site),
      'DB_USER' => 'cb_' . str_replace('-', '_', $cb),
      'DB_PASSWORD' => colony_secret("colony_cb_{$cb}_db"),
      'DB_HOST' => "$dbHost:$dbPort",
      'DB_CHARSET' => 'utf8mb4',
      'DB_COLLATE' => '',
    ];
    // Keys and salts per site, from the codebase's salt: a site's cookies
    // are no good on another site.
    foreach (['AUTH', 'SECURE_AUTH', 'LOGGED_IN', 'NONCE'] as $k) {
      $c["{$k}_KEY"] = hash('sha256', "$salt\0$site\0{$k}_KEY");
      $c["{$k}_SALT"] = hash('sha256', "$salt\0$site\0{$k}_SALT");
    }
    if (colony_db_ca() !== '') {
      // A managed database: TLS. ponytail: wpdb cannot take a CA bundle, so
      // the server's certificate is not verified (the registry's is); a
      // wp-content/db.php with mysqli_ssl_set would.
      // MYSQLI_CLIENT_SSL; mysqli may not be loaded here (cron's php)
      $c['MYSQL_CLIENT_FLAGS'] = 2048;
    }
    // Every domain of the site answers as itself; the URLs in the database
    // (siteurl, home) are only the install's.
    $c['WP_HOME'] = $c['WP_SITEURL'] = "https://$host";
    // On the host, beside the site's files: an upload outlives the task.
    $tmp = getenv('COLONY_TEMP_DIR');
    if (is_string($tmp) && $tmp !== '') {
      $c['WP_TEMP_DIR'] = "$tmp/$site/";
    }
    // The cron service runs due events; the image is immutable, so plugins,
    // themes and core change with a new image (colony deploy), not in place.
    $c['DISABLE_WP_CRON'] = TRUE;
    $c['DISALLOW_FILE_MODS'] = TRUE;
    $c['FORCE_SSL_ADMIN'] = TRUE;
    return ['constants' => $c, 'table_prefix' => 'wp_', 'site' => $site, 'host' => $host];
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
$_colony = colony_wp_main(PHP_SAPI === 'cli', $_SERVER, function_exists('apcu_enabled') && apcu_enabled(), 'colony_registry', 'colony_respond');
foreach ($_colony['constants'] as $_colony_name => $_colony_value) {
  if (!defined($_colony_name)) {
    define($_colony_name, $_colony_value);
  }
}
// wp-config.php's scope is global on the web, a method's under WP-CLI.
$table_prefix = $GLOBALS['table_prefix'] = $_colony['table_prefix'];
$GLOBALS['wp_filter'] = colony_add_upload_filter($GLOBALS['wp_filter'] ?? NULL, $_colony['site'], $_colony['host']);
unset($_colony, $_colony_name, $_colony_value);
// @codeCoverageIgnoreEnd
