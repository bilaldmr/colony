<?php

declare(strict_types=1);

namespace Colony\Tests;

use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * colony_registry and the drop-in's queries against the real engines, with
 * the registry schema from the Go migrations. Needs COLONY_TEST_DB_HOST and
 * the ports of `make testdb-up` (CI provides them); skipped otherwise.
 */
final class RegistryTest extends TestCase {

  private string $dir = '';

  /** Removes what prepare() added; runs after a failed test too. */
  private ?\Closure $cleanup = NULL;

  protected function setUp(): void {
    $this->dir = Fixtures::secretsDir();
  }

  protected function tearDown(): void {
    if ($this->cleanup !== NULL) {
      ($this->cleanup)();
    }
    Fixtures::removeDir($this->dir);
    foreach (['COLONY_SECRETS_DIR', 'COLONY_DB_DRIVER', 'COLONY_DB_HOST', 'COLONY_DB_PORT'] as $v) {
      putenv($v);
    }
  }

  /** @return iterable<string, array{string, string}> */
  public static function engines(): iterable {
    yield 'mariadb' => ['mysql', 'COLONY_TEST_MARIADB_PORT'];
    yield 'postgres' => ['pgsql', 'COLONY_TEST_POSTGRES_PORT'];
  }

  /** Root connection to $db, set up with the registry schema, colony_ro and two sites. */
  private function prepare(string $driver, string $portVar): string {
    $host = getenv('COLONY_TEST_DB_HOST');
    $port = getenv($portVar);
    if (!is_string($host) || $host === '' || !is_string($port) || $port === '') {
      self::markTestSkipped("needs COLONY_TEST_DB_HOST and $portVar (make testdb-up)");
    }
    $opts = [\PDO::ATTR_ERRMODE => \PDO::ERRMODE_EXCEPTION];
    $migration = (string) file_get_contents(__DIR__ . '/../../../internal/adapters/sqldb/migrations/' . ($driver === 'pgsql' ? 'postgres' : 'mariadb') . '/001_init.sql');
    if ($driver === 'pgsql') {
      $root = new \PDO("pgsql:host=$host;port=$port;dbname=postgres", 'postgres', 'test', $opts);
      if (!self::exists($root, "SELECT 1 FROM pg_database WHERE datname = 'colony'")) {
        $root->exec('CREATE DATABASE colony');
      }
      if (!self::exists($root, "SELECT 1 FROM pg_roles WHERE rolname = 'colony_ro'")) {
        $root->exec("CREATE ROLE colony_ro LOGIN PASSWORD 'ro-pass'");
      }
      $root->exec("ALTER ROLE colony_ro PASSWORD 'ro-pass'");
      $root = new \PDO("pgsql:host=$host;port=$port;dbname=colony", 'postgres', 'test', $opts);
      $root->exec($migration);
      $root->exec('GRANT CONNECT ON DATABASE colony TO colony_ro');
      $root->exec('GRANT USAGE ON SCHEMA public TO colony_ro');
      $root->exec('GRANT SELECT ON sites, domains TO colony_ro');
    }
    else {
      $root = new \PDO("mysql:host=$host;port=$port", 'root', 'test', $opts);
      $root->exec('CREATE DATABASE IF NOT EXISTS colony');
      $root->exec($migration);
      $root->exec("CREATE USER IF NOT EXISTS colony_ro@'%' IDENTIFIED BY 'ro-pass'");
      $root->exec("ALTER USER colony_ro@'%' IDENTIFIED BY 'ro-pass'");
      $root->exec("GRANT SELECT ON colony.sites TO colony_ro@'%'");
      $root->exec("GRANT SELECT ON colony.domains TO colony_ro@'%'");
      $root->exec('USE colony');
    }
    $cb = 'php' . bin2hex(random_bytes(4));
    $root->prepare('DELETE FROM sites WHERE codebase = ?')->execute([$cb]);
    $root->prepare('DELETE FROM codebases WHERE name = ?')->execute([$cb]);
    $root->prepare("INSERT INTO codebases (name, image, port, docroot) VALUES (?, 'img', 80, '/var/www/html/web')")->execute([$cb]);
    foreach ([
      ["{$cb}a", 'active', ["{$cb}a.example.com", "www.{$cb}a.example.com"]],
      ["{$cb}b", 'installing', ["{$cb}b.example.com"]],
    ] as [$site, $status, $hosts]) {
      $root->prepare('INSERT INTO sites (name, codebase, status) VALUES (?, ?, ?)')->execute([$site, $cb, $status]);
      foreach ($hosts as $i => $h) {
        $root->prepare('INSERT INTO domains (host, site, is_primary) VALUES (?, ?, ?)')->execute([
          $h,
          $site,
          $i === 0 ? 1 : 0,
        ]);
      }
    }
    $this->cleanup = static function () use ($root, $cb): void {
      $root->prepare('DELETE FROM sites WHERE codebase = ?')->execute([$cb]);
      $root->prepare('DELETE FROM codebases WHERE name = ?')->execute([$cb]);
    };
    putenv("COLONY_DB_DRIVER=$driver");
    putenv("COLONY_DB_HOST=$host");
    putenv("COLONY_DB_PORT=$port");
    return $cb;
  }

  private static function exists(\PDO $pdo, string $sql): bool {
    $st = $pdo->query($sql);
    return $st !== FALSE && $st->fetchColumn() !== FALSE;
  }

  #[DataProvider('engines')]
  public function testQueriesOnTheRealEngine(string $driver, string $portVar): void {
    $cb = $this->prepare($driver, $portVar);
    file_put_contents("$this->dir/colony_registry_ro", "ro-pass\n");
    $pdo = colony_registry();
    self::assertSame("{$cb}a", colony_lookup($pdo, "www.{$cb}a.example.com", $cb, FALSE));
    self::assertNull(colony_lookup($pdo, "{$cb}b.example.com", $cb, FALSE));
    self::assertSame("{$cb}b", colony_lookup($pdo, "{$cb}b.example.com", $cb, TRUE));
    self::assertSame(["{$cb}a.example.com"], colony_hosts($pdo, $cb));
    self::assertSame(["{$cb}a.example.com", "www.{$cb}a.example.com"], colony_domains($pdo, "{$cb}a"));
    // Read-only: the registry user cannot change anything.
    $this->expectException(\PDOException::class);
    $pdo->exec("DELETE FROM sites WHERE codebase = '$cb'");
  }

  #[DataProvider('engines')]
  public function testWrongPasswordHidesTheDsn(string $driver, string $portVar): void {
    $this->prepare($driver, $portVar);
    file_put_contents("$this->dir/colony_registry_ro", 'wrong');
    try {
      colony_registry();
      self::fail('no exception');
    }
    catch (\PDOException $e) {
      self::assertSame('Registry connection failed.', $e->getMessage());
    }
  }

  public function testUnreachableNeedsNoServer(): void {
    file_put_contents("$this->dir/colony_registry_ro", 'x');
    putenv('COLONY_DB_HOST=127.0.0.1');
    putenv('COLONY_DB_PORT=1');
    try {
      colony_registry();
      self::fail('no exception');
    }
    catch (\PDOException $e) {
      self::assertSame('Registry connection failed.', $e->getMessage(), 'no host, user or password in the message');
    }
  }

  public function testMissingSecretIsUnavailableToo(): void {
    $this->expectException(\PDOException::class);
    $this->expectExceptionMessage('Registry connection failed.');
    colony_registry();
  }

}
