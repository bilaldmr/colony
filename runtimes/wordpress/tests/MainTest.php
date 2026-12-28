<?php

declare(strict_types=1);

namespace Colony\Tests;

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
      'COLONY_DB_HOST',
      'COLONY_DB_PORT',
      'COLONY_DB_CA',
      'COLONY_TEMP_DIR',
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
   * @param array<mixed> $server
   * @return array{constants: array<string, string|bool|int>, table_prefix: string, site: string, host: string}
   */
  private function boot(array &$server, bool $cli = FALSE, bool $apcu = FALSE, ?\Closure $registry = NULL): array {
    return colony_wp_main($cli, $server, $apcu, $registry ?? $this->registry(), [Fixtures::class, 'respond']);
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
    putenv('COLONY_CODEBASE=default');
    $this->expectCliError('Unknown site.', ['REQUEST_URI' => '/_colony/health']);
  }

  public function testCodebaseRequired(): void {
    putenv('COLONY_CODEBASE=');
    $this->expectException(\RuntimeException::class);
    $this->expectExceptionMessage('COLONY_CODEBASE is required');
    $server = ['HTTP_HOST' => 'blog-1.example.com'];
    $this->boot($server);
  }

  public function testUnknownHosts(): void {
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'nope.example.com']);
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => ['x'], 'REQUEST_URI' => ['x']]);
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'new.example.com'], FALSE, NULL);
    $this->expectCliError('Unknown site.', ['HTTP_HOST' => 'nope.example.com']);
  }

  public function testRegistryDown(): void {
    $this->expectResponse(503, "Registry unavailable.\n", ['HTTP_HOST' => 'blog-1.example.com'], FALSE, self::down());
    $this->expectCliError('Colony registry unavailable.', ['HTTP_HOST' => 'blog-1.example.com'], self::down());
  }

  public function testSite(): void {
    $server = [
      'HTTP_HOST' => 'WWW.Blog.Example.org:443',
      'REQUEST_URI' => '/',
      'HTTP_X_FORWARDED_PROTO' => 'https',
      'REMOTE_ADDR' => '10.0.1.7',
    ];
    $r = $this->boot($server);
    self::assertSame(1, $this->opened);
    self::assertSame('blog-1', colony_site());
    self::assertSame('on', $server['HTTPS'], 'Traefik over HTTPS');
    self::assertSame(['wp_', 'blog-1', 'www.blog.example.org'], [$r['table_prefix'], $r['site'], $r['host']]);
    $c = $r['constants'];
    self::assertSame([
      'DB_NAME' => 'site_blog_1', 'DB_USER' => 'cb_default', 'DB_PASSWORD' => 'dbpass', 'DB_HOST' => 'db:3306',
      'DB_CHARSET' => 'utf8mb4', 'DB_COLLATE' => '',
    ], array_slice($c, 0, 6));
    self::assertSame(hash('sha256', "salt\0blog-1\0AUTH_KEY"), $c['AUTH_KEY'], 'per site');
    $keys = array_filter($c, static fn(string $k): bool => str_ends_with($k, '_KEY') || str_ends_with($k, '_SALT'), ARRAY_FILTER_USE_KEY);
    self::assertCount(8, array_unique($keys));
    self::assertSame('https://www.blog.example.org', $c['WP_HOME']);
    self::assertSame('https://www.blog.example.org', $c['WP_SITEURL']);
    self::assertSame([TRUE, TRUE, TRUE], [$c['DISABLE_WP_CRON'], $c['DISALLOW_FILE_MODS'], $c['FORCE_SSL_ADMIN']]);
    self::assertArrayNotHasKey('WP_TEMP_DIR', $c);
    self::assertArrayNotHasKey('MYSQL_CLIENT_FLAGS', $c);
  }

  public function testForwardedProtoOnlyFromTraefik(): void {
    foreach ([['https', '8.8.8.8'], ['http', '10.0.0.2'], ['https', NULL]] as [$proto, $ip]) {
      $server = ['HTTP_HOST' => 'blog-1.example.com', 'HTTP_X_FORWARDED_PROTO' => $proto, 'REMOTE_ADDR' => $ip];
      $this->boot($server);
      self::assertArrayNotHasKey('HTTPS', $server, "$proto from $ip");
    }
  }

  public function testInstallingSiteOnTheCli(): void {
    $server = ['HTTP_HOST' => 'new.example.com'];
    self::assertSame('site_new', $this->boot($server, TRUE)['constants']['DB_NAME']);
  }

  public function testEnvironment(): void {
    putenv('COLONY_TEMP_DIR=/var/www/tmp');
    putenv('COLONY_DB_HOST=managed.example');
    putenv('COLONY_DB_PORT=3307');
    putenv('COLONY_DB_CA=/etc/colony/db-ca.pem');
    $server = ['HTTP_HOST' => 'blog-1.example.com'];
    $c = $this->boot($server)['constants'];
    self::assertSame(['/var/www/tmp/blog-1/', 'managed.example:3307', 2048], [
      $c['WP_TEMP_DIR'],
      $c['DB_HOST'],
      $c['MYSQL_CLIENT_FLAGS'],
    ]);
  }

  public function testMissingCodebaseSecret(): void {
    unlink("$this->dir/colony_cb_default_salt");
    $this->expectException(\RuntimeException::class);
    $this->expectExceptionMessage('Colony secret colony_cb_default_salt is missing or empty.');
    $server = ['HTTP_HOST' => 'blog-1.example.com'];
    $this->boot($server);
  }

  public function testApcuCachesLookups(): void {
    if (!function_exists('apcu_enabled') || !apcu_enabled()) {
      self::markTestSkipped('needs APCu with apc.enable_cli=1');
    }
    $server = ['HTTP_HOST' => 'blog-1.example.com'];
    $this->boot($server, FALSE, TRUE);
    self::assertSame('blog-1', apcu_fetch('colony:default:blog-1.example.com:0'));
    $this->boot($server, FALSE, TRUE, self::down());
    self::assertSame(1, $this->opened, 'a hit never opens the registry');
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'nope.example.com'], TRUE);
    self::assertSame('', apcu_fetch('colony:default:nope.example.com:0'), 'the not-found marker');
    $this->expectResponse(404, "Unknown site.\n", ['HTTP_HOST' => 'nope.example.com'], TRUE, self::down());
  }

}
