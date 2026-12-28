<?php

declare(strict_types=1);

namespace Colony\Tests;

use PHPUnit\Framework\TestCase;

final class HostsCommandTest extends TestCase {

  /** @var resource */
  private $out;

  /** @var resource */
  private $err;

  protected function setUp(): void {
    $out = fopen('php://memory', 'w+');
    $err = fopen('php://memory', 'w+');
    self::assertIsResource($out);
    self::assertIsResource($err);
    $this->out = $out;
    $this->err = $err;
    putenv('COLONY_CODEBASE=default');
  }

  protected function tearDown(): void {
    putenv('COLONY_CODEBASE');
  }

  /** @param resource $stream */
  private static function read($stream): string {
    rewind($stream);
    return (string) stream_get_contents($stream);
  }

  public function testUsage(): void {
    $registry = static fn(): \PDO => self::fail('registry must not be opened');
    self::assertSame(2, colony_hosts_command(['colony-wp-config.php'], $registry, $this->out, $this->err));
    self::assertSame(2, colony_hosts_command(['colony-wp-config.php', 'other'], $registry, $this->out, $this->err));
    self::assertSame('', self::read($this->out));
    self::assertSame(str_repeat("Usage: php colony-wp-config.php hosts\n", 2), self::read($this->err));
  }

  public function testPrintsPrimaryHosts(): void {
    $pdo = Fixtures::registry();
    Fixtures::site($pdo, 'b', 'default', 'active', ['b.example.com', 'www.b.example.com']);
    Fixtures::site($pdo, 'a', 'default', 'active', ['a.example.com']);
    Fixtures::site($pdo, 'c', 'other', 'active', ['c.example.com']);
    self::assertSame(0, colony_hosts_command(['x', 'hosts'], static fn(): \PDO => $pdo, $this->out, $this->err));
    self::assertSame("a.example.com\nb.example.com\n", self::read($this->out));
    self::assertSame('', self::read($this->err));
  }

  public function testNoCodebaseListsNothing(): void {
    putenv('COLONY_CODEBASE');
    $pdo = Fixtures::registry();
    Fixtures::site($pdo, 'a', 'default', 'active', ['a.example.com']);
    self::assertSame(0, colony_hosts_command(['x', 'hosts'], static fn(): \PDO => $pdo, $this->out, $this->err));
    self::assertSame('', self::read($this->out));
  }

  public function testRegistryUnavailable(): void {
    $registry = static fn(): \PDO => throw new \PDOException('down');
    self::assertSame(1, colony_hosts_command(['x', 'hosts'], $registry, $this->out, $this->err));
    self::assertSame("Registry unavailable.\n", self::read($this->err));
  }

}
