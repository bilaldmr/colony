<?php

declare(strict_types=1);

namespace Colony\Tests;

use Pdo\Mysql;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

final class FunctionsTest extends TestCase {

  private string $dir = '';

  protected function setUp(): void {
    $this->dir = Fixtures::secretsDir();
    colony_site('');
  }

  protected function tearDown(): void {
    Fixtures::removeDir($this->dir);
    foreach (['COLONY_SECRETS_DIR', 'COLONY_DB_DRIVER', 'COLONY_DB_HOST', 'COLONY_DB_PORT', 'COLONY_DB_CA'] as $v) {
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
    yield 'leading hyphen' => ['-a.example', ''];
    yield 'underscore' => ['a_b.example', ''];
    yield 'header injection' => ["a.example\r\nX: y", ''];
    yield 'label too long' => [str_repeat('a', 64) . '.example', ''];
    yield 'name too long' => [str_repeat('a.', 127) . 'ab', ''];
  }

  #[DataProvider('hosts')]
  public function testNormalizeHost(string $in, string $want): void {
    self::assertSame($want, colony_normalize_host($in));
  }

  public function testStringsKeepsStringsAndInts(): void {
    self::assertSame(['a', '2'], colony_strings(['x' => 'a', 'y' => 2, 'z' => NULL, 'w' => 1.5, 'v' => ['n']]));
  }

  public function testRegistryQueries(): void {
    $pdo = Fixtures::registry();
    Fixtures::site($pdo, 'blog', 'default', 'active', ['blog.example.com', 'www.blog.example.org']);
    Fixtures::site($pdo, 'shop', 'default', 'installing', ['shop.example.com']);
    Fixtures::site($pdo, 'news', 'other', 'active', ['news.example.com']);
    Fixtures::site($pdo, 'old', 'default', 'deleting', ['old.example.com']);

    self::assertSame('blog', colony_lookup($pdo, 'www.blog.example.org', 'default', FALSE));
    self::assertNull(colony_lookup($pdo, 'news.example.com', 'default', FALSE), 'other codebase');
    self::assertNull(colony_lookup($pdo, 'shop.example.com', 'default', FALSE), 'installing: not served on the web');
    self::assertSame('shop', colony_lookup($pdo, 'shop.example.com', 'default', TRUE), 'installing: served on the CLI');
    self::assertNull(colony_lookup($pdo, 'old.example.com', 'default', TRUE), 'deleting');
    self::assertNull(colony_lookup($pdo, 'nope.example.com', 'default', TRUE));

    self::assertSame(['blog.example.com'], colony_hosts($pdo, 'default'), 'primary hosts of active sites only');
    self::assertSame(['blog.example.com', 'www.blog.example.org'], colony_domains($pdo, 'blog'));
    self::assertSame([], colony_domains($pdo, 'missing'));
  }

  public function testTrustedHosts(): void {
    $patterns = colony_trusted_hosts(['blog.example.com']);
    self::assertSame(['^blog\.example\.com\.?$'], $patterns);
    $re = '/' . $patterns[0] . '/';
    self::assertSame(1, preg_match($re, 'blog.example.com'));
    self::assertSame(1, preg_match($re, 'blog.example.com.'));
    self::assertSame(0, preg_match($re, 'blogxexample.com'));
    self::assertSame(0, preg_match($re, 'evil.blog.example.com.attacker'));
  }

  public function testSecretsDir(): void {
    self::assertSame($this->dir, colony_secrets_dir());
    putenv('COLONY_SECRETS_DIR=');
    self::assertSame('/run/secrets', colony_secrets_dir());
    putenv('COLONY_SECRETS_DIR');
    self::assertSame('/run/secrets', colony_secrets_dir());
  }

  public function testSecret(): void {
    file_put_contents("$this->dir/s1", "value\r\n");
    self::assertSame('value', colony_secret('s1'));
    file_put_contents("$this->dir/empty", "\n");
    foreach (['empty', 'missing'] as $name) {
      try {
        colony_secret($name);
        self::fail("$name: no exception");
      }
      catch (\RuntimeException $e) {
        self::assertSame("Colony secret $name is missing or empty.", $e->getMessage());
      }
    }
  }

  public function testSite(): void {
    self::assertSame('', colony_site());
    self::assertSame('blog', colony_site('blog'));
    self::assertSame('blog', colony_site());
  }

  public function testAppSecret(): void {
    file_put_contents("$this->dir/colony_app.shop.KEY", 'site-value');
    file_put_contents("$this->dir/colony_app._.KEY", 'codebase-value');
    file_put_contents("$this->dir/colony_app._.OTHER", "keeps\nnewlines\n");

    self::assertSame('codebase-value', colony_app_secret('KEY'), 'before a site is picked');
    colony_site('shop');
    self::assertSame('site-value', colony_app_secret('KEY'), 'site wins');
    self::assertSame("keeps\nnewlines\n", colony_app_secret('OTHER'), 'codebase fallback, value untouched');
    self::assertNull(colony_app_secret('NONE'));
    colony_site('blog');
    self::assertSame('codebase-value', colony_app_secret('KEY'), 'another site does not see shop\'s');
  }

  public function testDriverAndAddress(): void {
    self::assertSame('mysql', colony_db_driver());
    self::assertSame(['db', '3306'], colony_db_address());
    putenv('COLONY_DB_DRIVER=pgsql');
    self::assertSame('pgsql', colony_db_driver());
    self::assertSame(['db', '5432'], colony_db_address());
    putenv('COLONY_DB_DRIVER=oracle');
    self::assertSame('mysql', colony_db_driver(), 'anything else is mysql');
    putenv('COLONY_DB_HOST=10.0.0.5');
    putenv('COLONY_DB_PORT=13306');
    self::assertSame(['10.0.0.5', '13306'], colony_db_address());
  }

  public function testMysqlTls(): void {
    self::assertSame([], colony_mysql_tls(), 'no CA: no options');
    putenv('COLONY_DB_CA=/etc/colony/db-ca.pem');
    self::assertSame([Mysql::ATTR_SSL_CA => '/etc/colony/db-ca.pem', Mysql::ATTR_SSL_VERIFY_SERVER_CERT => TRUE], colony_mysql_tls());
    putenv('COLONY_DB_DRIVER=pgsql');
    self::assertSame([], colony_mysql_tls(), 'libpq takes PGSSL* from the environment');
  }

}
