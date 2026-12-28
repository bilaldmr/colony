<?php

declare(strict_types=1);

namespace Colony\Tests;

use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\Attributes\RunInSeparateProcess;
use PHPUnit\Framework\TestCase;

final class FunctionsTest extends TestCase {

  private string $dir = '';

  protected function setUp(): void {
    $this->dir = Fixtures::secretsDir();
    colony_site('');
  }

  protected function tearDown(): void {
    Fixtures::removeDir($this->dir);
    foreach (['COLONY_SECRETS_DIR', 'COLONY_DB_HOST', 'COLONY_DB_PORT', 'COLONY_DB_CA'] as $v) {
      putenv($v);
    }
    colony_site('');
  }

  /** @return iterable<string, array{string, string}> */
  public static function hosts(): iterable {
    yield 'plain' => ['blog.example.com', 'blog.example.com'];
    yield 'case and spaces' => ['  Blog.Example.COM ', 'blog.example.com'];
    yield 'port' => ['blog.example.com:8443', 'blog.example.com'];
    yield 'trailing dot' => ['blog.example.com.', 'blog.example.com'];
    yield 'empty' => ['', ''];
    yield 'only a dot' => ['.', ''];
    yield 'empty label' => ['a..b', ''];
    yield 'underscore' => ['a_b.example', ''];
    yield 'header injection' => ["a.example\r\nX: y", ''];
    yield 'name too long' => [str_repeat('a.', 127) . 'ab', ''];
  }

  #[DataProvider('hosts')]
  public function testNormalizeHost(string $in, string $want): void {
    self::assertSame($want, colony_normalize_host($in));
  }

  public function testRegistryQueries(): void {
    $pdo = Fixtures::registry();
    Fixtures::site($pdo, 'blog', 'default', 'active', ['blog.example.com', 'www.blog.example.org']);
    Fixtures::site($pdo, 'shop', 'default', 'installing', ['shop.example.com']);
    Fixtures::site($pdo, 'news', 'other', 'active', ['news.example.com']);
    self::assertSame('blog', colony_lookup($pdo, 'www.blog.example.org', 'default', FALSE));
    self::assertNull(colony_lookup($pdo, 'news.example.com', 'default', FALSE), 'other codebase');
    self::assertNull(colony_lookup($pdo, 'shop.example.com', 'default', FALSE), 'installing: not served on the web');
    self::assertSame('shop', colony_lookup($pdo, 'shop.example.com', 'default', TRUE), 'installing: served on the CLI');
    self::assertSame(['blog.example.com'], colony_hosts($pdo, 'default'), 'primary hosts of active sites only');
    $pdo->exec("INSERT INTO domains (host, site, is_primary) VALUES (NULL, 'blog', 1)");
    self::assertSame(['blog.example.com'], colony_hosts($pdo, 'default'), 'only strings');
  }

  public function testSecretsDir(): void {
    self::assertSame($this->dir, colony_secrets_dir());
    putenv('COLONY_SECRETS_DIR');
    self::assertSame('/run/secrets', colony_secrets_dir());
  }

  public function testSecret(): void {
    file_put_contents("$this->dir/s1", "value\r\n");
    self::assertSame('value', colony_secret('s1'));
    try {
      colony_secret('missing');
      self::fail('no exception');
    }
    catch (\RuntimeException $e) {
      self::assertSame('Colony secret missing is missing or empty.', $e->getMessage());
    }
  }

  public function testAppSecret(): void {
    file_put_contents("$this->dir/colony_app.shop.KEY", 'site-value');
    file_put_contents("$this->dir/colony_app._.KEY", 'codebase-value');
    self::assertSame('codebase-value', colony_app_secret('KEY'), 'before a site is picked');
    colony_site('shop');
    self::assertSame('site-value', colony_app_secret('KEY'), 'site wins');
    self::assertNull(colony_app_secret('NONE'));
  }

  public function testAddressAndCa(): void {
    self::assertSame(['db', '3306'], colony_db_address());
    self::assertSame('', colony_db_ca());
    putenv('COLONY_DB_HOST=10.0.0.5');
    putenv('COLONY_DB_PORT=13306');
    putenv('COLONY_DB_CA=/etc/colony/db-ca.pem');
    self::assertSame(['10.0.0.5', '13306'], colony_db_address());
    self::assertSame('/etc/colony/db-ca.pem', colony_db_ca());
  }

  /** @return iterable<string, array{string, bool}> */
  public static function ips(): iterable {
    yield 'overlay' => ['10.0.1.5', TRUE];
    yield 'docker bridge' => ['172.18.0.3', TRUE];
    yield 'lan' => ['192.168.1.2', TRUE];
    yield 'loopback' => ['127.0.0.1', TRUE];
    yield 'public' => ['8.8.8.8', FALSE];
    yield 'empty' => ['', FALSE];
    yield 'garbage' => ['10.0.0.300', FALSE];
  }

  #[DataProvider('ips')]
  public function testPrivateIp(string $ip, bool $want): void {
    self::assertSame($want, colony_private_ip($ip));
  }

  public function testUploadFilter(): void {
    self::assertSame('', colony_content_dir(), 'before wp-config defines ABSPATH');
    $other = ['function' => 'strval', 'accepted_args' => 1];
    $filters = colony_add_upload_filter(['init' => [], 'upload_dir' => [10 => [$other], 5 => []]], 'blog', 'b.example');
    self::assertIsArray($filters['upload_dir']);
    self::assertSame([10, 5], array_keys($filters['upload_dir']), 'other priorities kept');
    $prio = $filters['upload_dir'][10];
    self::assertIsArray($prio);
    self::assertSame($other, $prio[0]);
    $mine = $prio[1];
    self::assertIsArray($mine);
    self::assertSame(1, $mine['accepted_args']);
    self::assertIsCallable($mine['function']);
    $dir = ($mine['function'])(['subdir' => '/x']);
    self::assertIsArray($dir);
    self::assertSame('/uploads/blog/x', $dir['path'], 'no content dir yet: relative to nothing');
    self::assertArrayHasKey('init', $filters);
    foreach ([NULL, 'garbage', ['upload_dir' => 'x'], ['upload_dir' => [10 => 'x']]] as $bad) {
      $f = colony_add_upload_filter($bad, 's', 'h');
      self::assertIsArray($f['upload_dir']);
      self::assertIsArray($f['upload_dir'][10]);
      self::assertCount(1, $f['upload_dir'][10]);
    }
  }

  #[RunInSeparateProcess]
  public function testContentDir(): void {
    define('ABSPATH', '/var/www/html/');
    self::assertSame('/var/www/html/wp-content', colony_content_dir());
    define('WP_CONTENT_DIR', '/srv/content');
    self::assertSame('/srv/content', colony_content_dir());
  }

  public function testUploadDir(): void {
    $wp = ['path' => '/var/www/html/wp-content/uploads/2026/12', 'url' => 'https://x/wp-content/uploads/2026/12', 'subdir' => '/2026/12',
      'basedir' => '/var/www/html/wp-content/uploads', 'baseurl' => 'https://x/wp-content/uploads', 'error' => FALSE];
    self::assertSame([
      'path' => '/var/www/html/wp-content/uploads/blog/2026/12',
      'url' => 'https://www.blog.org/wp-content/uploads/2026/12',
      'basedir' => '/var/www/html/wp-content/uploads/blog',
      'baseurl' => 'https://www.blog.org/wp-content/uploads',
      'subdir' => '/2026/12',
      'error' => FALSE,
    ], colony_upload_dir($wp, '/var/www/html/wp-content', 'blog', 'www.blog.org'));
    $flat = colony_upload_dir(['subdir' => ['garbage']], '/c', 'blog', 'h');
    self::assertSame(['/c/uploads/blog', 'https://h/wp-content/uploads'], [$flat['path'], $flat['url']]);
    self::assertSame('/c/uploads/blog', colony_upload_dir([], '/c', 'blog', 'h')['path']);
  }

}
