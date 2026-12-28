<?php

declare(strict_types=1);

namespace Colony\Tests;

use Pdo\Mysql;
use PHPUnit\Framework\TestCase;

final class MainTest extends TestCase {

  private string $dir = '';

  private \PDO $pdo;

  private int $opened = 0;

  protected function setUp(): void {
    $this->dir = Fixtures::secretsDir();
    file_put_contents("$this->dir/colony_cb_default_db", "dbpass\n");
    file_put_contents("$this->dir/colony_cb_default_salt", "salt\n");
    putenv('COLONY_CODEBASE=default');
    $this->pdo = Fixtures::registry();
    Fixtures::site($this->pdo, 'blog-1', 'default', 'active', ['blog-1.example.com', 'www.blog.example.org']);
    Fixtures::site($this->pdo, 'new', 'default', 'installing', ['new.example.com']);
    colony_site('');
    $this->opened = 0;
    if (function_exists('apcu_clear_cache')) {
      apcu_clear_cache();
    }
  }

  protected function tearDown(): void {
    Fixtures::removeDir($this->dir);
    foreach ([
      'COLONY_SECRETS_DIR',
      'COLONY_CODEBASE',
      'COLONY_DB_DRIVER',
      'COLONY_DB_HOST',
      'COLONY_DB_PORT',
      'COLONY_DB_CA',
      'COLONY_TEMP_DIR',
      'COLONY_TRUSTED_PROXIES',
    ] as $v) {
      putenv($v);
    }
    colony_site('');
  }

  private function registry(): \Closure {
    return function (): \PDO {
      $this->opened++;
      return $this->pdo;
    };
  }

  private static function down(): \Closure {
    return static fn(): \PDO => throw new \PDOException('connection refused');
  }

  /**
   * Runs colony_main; returns [databases, settings, config].
   *
   * @param array<mixed> $server
   * @param array<mixed> $databases
   * @param array<mixed> $settings
   * @param array<mixed> $config
   * @return array{array<mixed>, array<mixed>, array<mixed>}
   */
  private function boot(array $server, bool $cli = FALSE, bool $apcu = FALSE, ?\Closure $registry = NULL, array $databases = [], array $settings = [], array $config = []): array {
    colony_main($cli, $server, $databases, $settings, $config, $apcu, $registry ?? $this->registry(), [
      Fixtures::class,
      'respond',
    ]);
    return [$databases, $settings, $config];
  }

  /** @param array<mixed> $server */
  private function expectResponse(int $status, string $body, array $server, bool $apcu = FALSE, ?\Closure $registry = NULL): void {
    try {
      $this->boot($server, FALSE, $apcu, $registry);
      self::fail("no $status response");
    }
    catch (Responded $r) {
      self::assertSame([$status, $body], [$r->status, $r->body]);
    }
  }

  /** @param array<mixed> $server */
  private function expectCliError(string $message, array $server, ?\Closure $registry = NULL): void {
    try {
      $this->boot($server, TRUE, FALSE, $registry);
      self::fail("no exception: $message");
    }
    catch (\RuntimeException $e) {
      self::assertNotInstanceOf(Responded::class, $e);
      self::assertSame($message, $e->getMessage());
    }
  }

  public function testHealthCheckNeedsNothing(): void {
    putenv('COLONY_CODEBASE');
    $this->expectResponse(200, "ok\n", ['REQUEST_URI' => '/_colony/health?x=1'], FALSE, self::down());
    self::assertSame(0, $this->opened);
  }

  public function testHealthPathIsNotSpecialOnTheCli(): void {
    $this->expectCliError('Unknown site.', ['REQUEST_URI' => '/_colony/health']);
  }

  public function testCodebaseRequired(): void {
    putenv('COLONY_CODEBASE=');
    $this->expectException(\RuntimeException::class);
    $this->expectExceptionMessage('COLONY_CODEBASE is required');
    $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
  }

  public function testUnknownAndInvalidHosts(): void {
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'nope.example.com']);
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'bad_host']);
    $this->expectResponse(404, "Unknown site.\n", []);
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => ['not', 'a', 'string'], 'REQUEST_URI' => ['x']]);
    $this->expectCliError('Unknown site.', ['HTTP_HOST' => 'nope.example.com']);
  }

  public function testOtherCodebaseIsNotServed(): void {
    putenv('COLONY_CODEBASE=other');
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'blog-1.example.com']);
  }

  public function testInstallingSiteOnlyOnTheCli(): void {
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'new.example.com']);
    [, $settings] = $this->boot(['HTTP_HOST' => 'new.example.com'], TRUE);
    self::assertSame('sites/default/files/new', $settings['file_public_path']);
  }

  public function testRegistryDown(): void {
    $this->expectResponse(503, "Registry unavailable.\n", ['HTTP_HOST' => 'blog-1.example.com'], FALSE, self::down());
    $this->expectCliError('Colony registry unavailable.', ['HTTP_HOST' => 'blog-1.example.com'], self::down());
  }

  public function testMariaDbSite(): void {
    [$databases, $settings] = $this->boot(['HTTP_HOST' => 'WWW.Blog.Example.org:443', 'REQUEST_URI' => '/node/1']);
    self::assertSame(1, $this->opened, 'one registry connection per uncached request');
    self::assertSame('blog-1', colony_site());
    self::assertSame([
      'default' => [
        'default' => [
          'database' => 'site_blog_1',
          'username' => 'cb_default',
          'password' => 'dbpass',
          'host' => 'db',
          'port' => '3306',
          'prefix' => '',
          'driver' => 'mysql',
          'charset' => 'utf8mb4',
          'collation' => 'utf8mb4_general_ci',
          'init_commands' => ['isolation_level' => 'SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED'],
        ],
      ],
    ], $databases);
    self::assertSame(hash('sha256', 'saltblog-1'), $settings['hash_salt'], 'salt is per site');
    self::assertSame('sites/default/files/blog-1', $settings['file_public_path']);
    self::assertSame('https://www.blog.example.org/sites/default/files', $settings['file_public_base_url'], 'the request host; one URL for every site');
    self::assertSame('/var/www/private/blog-1', $settings['file_private_path']);
    self::assertSame('/tmp', $settings['file_temp_path'], 'a service without the temp mount');
    self::assertSame('/var/www/private/blog-1/config', $settings['config_sync_directory'], 'no committed config here');
    self::assertSame(['^blog\-1\.example\.com\.?$', '^www\.blog\.example\.org\.?$'], $settings['trusted_host_patterns']);
    self::assertTrue($settings['reverse_proxy']);
    self::assertSame(['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '127.0.0.1'], $settings['reverse_proxy_addresses']);
    self::assertSame(2 | 4 | 8 | 16, $settings['reverse_proxy_trusted_headers'], 'X-Forwarded-* only, never Forwarded (1)');
    self::assertFalse($settings['update_free_access']);
  }

  public function testTrustedProxies(): void {
    putenv('COLONY_TRUSTED_PROXIES=130.176.0.0/18,2600:9000::/28');
    [, $settings] = $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
    self::assertSame(['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '127.0.0.1', '130.176.0.0/18', '2600:9000::/28'], $settings['reverse_proxy_addresses']);
  }

  public function testPostgreSqlSite(): void {
    putenv('COLONY_DB_DRIVER=pgsql');
    putenv('COLONY_DB_HOST=pg');
    [$databases] = $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
    self::assertSame([
      'database' => 'site_blog_1',
      'username' => 'cb_default',
      'password' => 'dbpass',
      'host' => 'pg',
      'port' => '5432',
      'prefix' => '',
      'driver' => 'pgsql',
    ], self::defaultTarget($databases));
  }

  public function testTempOnTheHost(): void {
    putenv('COLONY_TEMP_DIR=/var/www/tmp');
    [, $settings] = $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
    self::assertSame('/var/www/tmp/blog-1', $settings['file_temp_path']);
  }

  public function testManagedMariaDbVerifiesTls(): void {
    putenv('COLONY_DB_CA=/etc/colony/db-ca.pem');
    [$databases] = $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
    self::assertSame([Mysql::ATTR_SSL_CA => '/etc/colony/db-ca.pem', Mysql::ATTR_SSL_VERIFY_SERVER_CERT => TRUE],
      self::defaultTarget($databases)['pdo'] ?? NULL);
  }

  public function testCommittedConfig(): void {
    $root = sys_get_temp_dir() . '/colony-' . bin2hex(random_bytes(4));
    mkdir("$root/config/sync", 0777, TRUE);
    mkdir("$root/web");
    $cwd = (string) getcwd();
    chdir("$root/web");
    try {
      [, $settings] = $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
    }
    finally {
      chdir($cwd);
      foreach (["$root/config/sync", "$root/config", "$root/web", $root] as $d) {
        rmdir($d);
      }
    }
    self::assertSame('../config/sync', $settings['config_sync_directory']);
  }

  public function testKeepsWhatSettingsPhpSet(): void {
    $replica = ['database' => 'r'];
    [$databases, $settings] = $this->boot(['HTTP_HOST' => 'blog-1.example.com'], FALSE, FALSE, NULL,
      ['default' => ['replica' => [$replica]], 'other' => ['default' => ['database' => 'x']]],
      ['config_sync_directory' => '/config', 'custom' => 1]);
    self::assertIsArray($databases['default']);
    self::assertSame([$replica], $databases['default']['replica']);
    self::assertSame(['default' => ['database' => 'x']], $databases['other']);
    self::assertSame('/config', $settings['config_sync_directory']);
    self::assertSame(1, $settings['custom']);

    [$databases] = $this->boot(['HTTP_HOST' => 'blog-1.example.com'], FALSE, FALSE, NULL, ['default' => 'garbage']);
    self::assertSame('site_blog_1', self::defaultTarget($databases)['database']);
  }

  public function testTranslationsPerSite(): void {
    [, , $config] = $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
    self::assertSame(['locale.settings' => ['translation' => ['path' => 'sites/default/files/blog-1/translations']]], $config);

    // Other locale settings from settings.php are kept; garbage is replaced.
    [, , $config] = $this->boot(['HTTP_HOST' => 'blog-1.example.com'], FALSE, FALSE, NULL, [], [],
      ['locale.settings' => ['translation' => ['use_source' => 'local', 'path' => 'x']], 'other' => 1]);
    self::assertSame(['translation' => ['path' => 'sites/default/files/blog-1/translations', 'use_source' => 'local']], $config['locale.settings']);
    self::assertSame(1, $config['other']);
    [, , $config] = $this->boot(['HTTP_HOST' => 'blog-1.example.com'], FALSE, FALSE, NULL, [], [], ['locale.settings' => 'garbage']);
    self::assertSame(['translation' => ['path' => 'sites/default/files/blog-1/translations']], $config['locale.settings']);
    [, , $config] = $this->boot(['HTTP_HOST' => 'blog-1.example.com'], FALSE, FALSE, NULL, [], [], ['locale.settings' => ['translation' => 'garbage']]);
    self::assertSame(['translation' => ['path' => 'sites/default/files/blog-1/translations']], $config['locale.settings']);
  }

  public function testMissingCodebaseSecret(): void {
    unlink("$this->dir/colony_cb_default_db");
    $this->expectException(\RuntimeException::class);
    $this->expectExceptionMessage('Colony secret colony_cb_default_db is missing or empty.');
    $this->boot(['HTTP_HOST' => 'blog-1.example.com']);
  }

  private function requireApcu(): void {
    if (!function_exists('apcu_enabled') || !apcu_enabled()) {
      self::markTestSkipped('needs APCu with apc.enable_cli=1');
    }
  }

  public function testApcuCachesLookups(): void {
    $this->requireApcu();
    $server = ['HTTP_HOST' => 'blog-1.example.com'];
    $this->boot($server, FALSE, TRUE);
    self::assertSame('blog-1', apcu_fetch('colony:default:blog-1.example.com:0'));
    self::assertSame(['blog-1.example.com', 'www.blog.example.org'], apcu_fetch('colony:default:blog-1.example.com:0:domains'));

    // A cached hit never opens the registry, even when it is down.
    [, $settings] = $this->boot($server, FALSE, TRUE, self::down());
    self::assertSame(['^blog\-1\.example\.com\.?$', '^www\.blog\.example\.org\.?$'], $settings['trusted_host_patterns']);
    self::assertSame(1, $this->opened);

    // The CLI has its own cache entry (it also serves installing sites).
    $this->boot($server, TRUE, TRUE);
    self::assertSame('blog-1', apcu_fetch('colony:default:blog-1.example.com:1'));
  }

  public function testApcuCachesUnknownHosts(): void {
    $this->requireApcu();
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'nope.example.com'], TRUE);
    self::assertSame('', apcu_fetch('colony:default:nope.example.com:0'), 'the not-found marker');
    self::assertFalse(apcu_exists('colony:default:nope.example.com:0:domains'));
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'nope.example.com'], TRUE, self::down());
    self::assertSame(1, $this->opened);
  }

  public function testApcuHitWithoutDomains(): void {
    $this->requireApcu();
    // The name is cached but its domains expired: they are read again.
    apcu_store('colony:default:blog-1.example.com:0', 'blog-1', 30);
    [, $settings] = $this->boot(['HTTP_HOST' => 'blog-1.example.com'], FALSE, TRUE);
    self::assertSame(['^blog\-1\.example\.com\.?$', '^www\.blog\.example\.org\.?$'], $settings['trusted_host_patterns']);
    self::assertSame(1, $this->opened);

    apcu_store('colony:default:blog-1.example.com:0', 'blog-1', 30);
    apcu_delete('colony:default:blog-1.example.com:0:domains');
    $this->expectResponse(503, "Registry unavailable.\n", ['HTTP_HOST' => 'blog-1.example.com'], TRUE, self::down());
  }

  /**
   * @param array<mixed> $databases
   * @return array<mixed>
   */
  private static function defaultTarget(array $databases): array {
    $targets = $databases['default'] ?? NULL;
    self::assertIsArray($targets);
    $target = $targets['default'] ?? NULL;
    self::assertIsArray($target);
    return $target;
  }

}
