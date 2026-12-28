<?php

declare(strict_types=1);

namespace Colony\Tests;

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
    foreach (['COLONY_SECRETS_DIR', 'COLONY_DB_HOST', 'COLONY_DB_PORT'] as $v) {
      putenv($v);
    }
  }

  /** Root connection to $db, set up with the registry schema, colony_ro and two sites. */
  private function prepare(): string {
    $portVar = 'COLONY_TEST_MARIADB_PORT';
    $host = getenv('COLONY_TEST_DB_HOST');
    $port = getenv($portVar);
    if (!is_string($host) || $host === '' || !is_string($port) || $port === '') {
      self::markTestSkipped("needs COLONY_TEST_DB_HOST and $portVar (make testdb-up)");
    }
    $opts = [\PDO::ATTR_ERRMODE => \PDO::ERRMODE_EXCEPTION];
    $migration = (string) file_get_contents(__DIR__ . '/../../../internal/adapters/sqldb/migrations/mariadb/001_init.sql');
    $root = new \PDO("mysql:host=$host;port=$port", 'root', 'test', $opts);
    $root->exec('CREATE DATABASE IF NOT EXISTS colony');
    $root->exec($migration);
    $root->exec("CREATE USER IF NOT EXISTS colony_ro@'%' IDENTIFIED BY 'ro-pass'");
    $root->exec("ALTER USER colony_ro@'%' IDENTIFIED BY 'ro-pass'");
    $root->exec("GRANT SELECT ON colony.sites TO colony_ro@'%'");
    $root->exec("GRANT SELECT ON colony.domains TO colony_ro@'%'");
    $root->exec('USE colony');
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
    putenv("COLONY_DB_HOST=$host");
    putenv("COLONY_DB_PORT=$port");
    return $cb;
  }

  public function testQueriesOnTheRealEngine(): void {
    $cb = $this->prepare();
    file_put_contents("$this->dir/colony_registry_ro", "ro-pass\n");
    $pdo = colony_registry();
    self::assertSame("{$cb}a", colony_lookup($pdo, "www.{$cb}a.example.com", $cb, FALSE));
    self::assertNull(colony_lookup($pdo, "{$cb}b.example.com", $cb, FALSE));
    self::assertSame("{$cb}b", colony_lookup($pdo, "{$cb}b.example.com", $cb, TRUE));
    self::assertSame(["{$cb}a.example.com"], colony_hosts($pdo, $cb));
    // Read-only: the registry user cannot change anything.
    $this->expectException(\PDOException::class);
    $pdo->exec("DELETE FROM sites WHERE codebase = '$cb'");
  }

  public function testWrongPasswordHidesTheDsn(): void {
    $this->prepare();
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

  public function testTlsWithCaBundle(): void {
    file_put_contents("$this->dir/colony_registry_ro", 'x');
    putenv('COLONY_DB_HOST=127.0.0.1');
    putenv('COLONY_DB_PORT=1');
    putenv('COLONY_DB_CA=/nonexistent/ca.pem');
    try {
      colony_registry();
      self::fail('no exception');
    }
    catch (\PDOException $e) {
      self::assertSame('Registry connection failed.', $e->getMessage());
    }
    finally {
      putenv('COLONY_DB_CA');
    }
  }

  public function testMissingSecretIsUnavailableToo(): void {
    $this->expectException(\PDOException::class);
    $this->expectExceptionMessage('Registry connection failed.');
    colony_registry();
  }

}
