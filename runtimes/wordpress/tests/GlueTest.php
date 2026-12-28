<?php

declare(strict_types=1);

namespace Colony\Tests;

use PHPUnit\Framework\TestCase;

/**
 * The glue at the end of the drop-in, which ends the process or defines
 * constants, run in subprocesses as wp-config.php and the cron loop run it.
 */
final class GlueTest extends TestCase {

  private const FILE = __DIR__ . '/../colony-wp-config.php';

  /**
   * Runs PHP with $args and env; returns [exit code, stdout, stderr].
   *
   * @param list<string> $args
   * @param array<string, string> $env
   * @return array{int, string, string}
   */
  private static function php(array $args, array $env): array {
    // Errors on stdout whatever the php.ini (production sends them to stderr).
    $cmd = [PHP_BINARY, '-d', 'display_errors=1', '-d', 'log_errors=0', ...$args];
    $p = proc_open($cmd, [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes, NULL, $env + ['PATH' => (string) getenv('PATH')]);
    self::assertIsResource($p);
    $out = (string) stream_get_contents($pipes[1]);
    $err = (string) stream_get_contents($pipes[2]);
    fclose($pipes[1]);
    fclose($pipes[2]);
    return [proc_close($p), $out, $err];
  }

  public function testIncludingAgainIsSafe(): void {
    $result = require self::FILE;
    self::assertTrue($result === 1 || $result === NULL || $result === TRUE);
    self::assertTrue(function_exists('colony_wp_main'));
  }

  public function testHostsCommandUsage(): void {
    [$code, $out, $err] = self::php([self::FILE, 'other'], []);
    self::assertSame([2, '', "Usage: php colony-wp-config.php hosts\n"], [$code, $out, $err]);
  }

  public function testHostsCommandRegistryDown(): void {
    $dir = Fixtures::secretsDir();
    putenv('COLONY_SECRETS_DIR');
    file_put_contents("$dir/colony_registry_ro", 'x');
    [$code, , $err] = self::php([self::FILE, 'hosts'], [
      'COLONY_SECRETS_DIR' => $dir,
      'COLONY_CODEBASE' => 'default',
      'COLONY_DB_HOST' => '127.0.0.1',
      'COLONY_DB_PORT' => '1',
    ]);
    Fixtures::removeDir($dir);
    self::assertSame([1, "Registry unavailable.\n"], [$code, $err]);
  }

  public function testWpConfigScope(): void {
    // wp-config.php under WP-CLI against an unreachable registry: the
    // drop-in throws rather than defining anything.
    $code = '$_SERVER["HTTP_HOST"] = "blog.example.com"; require ' . var_export(self::FILE, TRUE) . '; echo defined("DB_NAME") ? "defined" : "none";';
    [$exit, $out] = self::php(['-r', $code], ['COLONY_CODEBASE' => 'default', 'COLONY_SECRETS_DIR' => '/nonexistent']);
    self::assertSame(255, $exit);
    self::assertStringContainsString('Colony registry unavailable.', $out);
  }

  public function testWebRequestInPhpCgi(): void {
    $cgi = dirname(PHP_BINARY) . '/php-cgi';
    if (!is_executable($cgi)) {
      self::markTestSkipped('needs php-cgi next to ' . PHP_BINARY);
    }
    $env = [
      'GATEWAY_INTERFACE' => 'CGI/1.1',
      'REDIRECT_STATUS' => '1',
      'SCRIPT_FILENAME' => (string) realpath(self::FILE),
      'REQUEST_METHOD' => 'GET',
      'REQUEST_URI' => '/_colony/health',
      'COLONY_CODEBASE' => 'default',
    ];
    $p = proc_open([$cgi], [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes, NULL, $env);
    self::assertIsResource($p);
    $out = (string) stream_get_contents($pipes[1]);
    fclose($pipes[1]);
    fclose($pipes[2]);
    proc_close($p);
    self::assertStringEndsWith("\r\n\r\nok\n", $out);
  }

}
