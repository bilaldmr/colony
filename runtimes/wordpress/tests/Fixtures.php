<?php

declare(strict_types=1);

namespace Colony\Tests;

final class Fixtures {

  /** In-memory registry with the tables and columns the drop-in reads. */
  public static function registry(): \PDO {
    $pdo = new \PDO('sqlite::memory:', NULL, NULL, [\PDO::ATTR_ERRMODE => \PDO::ERRMODE_EXCEPTION]);
    $pdo->exec('CREATE TABLE sites (name TEXT PRIMARY KEY, codebase TEXT NOT NULL, status TEXT NOT NULL)');
    $pdo->exec('CREATE TABLE domains (host TEXT PRIMARY KEY, site TEXT NOT NULL, is_primary INTEGER NOT NULL DEFAULT 0)');
    return $pdo;
  }

  /**
   * Adds a site and its domains (the first is primary).
   *
   * @param list<string> $hosts
   */
  public static function site(\PDO $pdo, string $name, string $codebase, string $status, array $hosts): void {
    $pdo->prepare('INSERT INTO sites (name, codebase, status) VALUES (?, ?, ?)')->execute([$name, $codebase, $status]);
    foreach ($hosts as $i => $host) {
      $pdo->prepare('INSERT INTO domains (host, site, is_primary) VALUES (?, ?, ?)')->execute([
        $host,
        $name,
        $i === 0 ? 1 : 0,
      ]);
    }
  }

  /** A fresh secrets directory, set as COLONY_SECRETS_DIR. */
  public static function secretsDir(): string {
    $dir = sys_get_temp_dir() . '/colony-secrets-' . bin2hex(random_bytes(6));
    mkdir($dir, 0o700);
    putenv("COLONY_SECRETS_DIR=$dir");
    return $dir;
  }

  public static function removeDir(string $dir): void {
    $files = glob("$dir/*");
    foreach ($files === FALSE ? [] : $files as $f) {
      unlink($f);
    }
    if (is_dir($dir)) {
      rmdir($dir);
    }
  }

  /** The respond callable for colony_wp_main: throws Responded. */
  public static function respond(int $status, string $body): never {
    throw new Responded($status, $body);
  }

}
