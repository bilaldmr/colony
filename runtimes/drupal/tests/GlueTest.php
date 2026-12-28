<?php

declare(strict_types=1);

namespace Colony\Tests;

use PHPUnit\Framework\TestCase;

/**
 * The glue at the end of the drop-in, which ends the process, run in
 * subprocesses as settings.php and the cron loop run it.
 */
final class GlueTest extends TestCase {

  private const FILE = __DIR__ . '/../colony.settings.php';

  /**
   * Runs PHP with $code and env; returns [exit code, stdout, stderr].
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

  /**
   * settings.php as a web request sees it: $_SERVER set, then the drop-in.
   *
   * @param array<string, string> $server
   */
  private static function settingsPhp(array $server): string {
    return '$_SERVER = ' . var_export($server, TRUE) . ' + $_SERVER; $databases = []; $settings = []; $config = []; require ' . var_export(self::FILE, TRUE) . '; echo json_encode([$databases, $settings]);';
  }

  public function testIncludingAgainIsSafe(): void {
    // settings.php can be read more than once in one process: the functions
    // are defined once, and with COLONY_NO_BOOT nothing boots.
    $result = require self::FILE;
    self::assertTrue($result === 1 || $result === NULL || $result === TRUE);
    self::assertTrue(function_exists('colony_main'));
  }

  public function testHostsCommandUsage(): void {
    [$code, $out, $err] = self::php([self::FILE, 'other'], []);
    self::assertSame([2, '', "Usage: php colony.settings.php hosts\n"], [$code, $out, $err]);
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

  public function testHealthCheck(): void {
    // The CLI SAPI (php -r): colony_main(cli: true) ignores the health path.
    // A web SAPI is what the containers run; the health branch itself is
    // covered in MainTest. Here: settings.php's scope is honoured.
    [$code, $out] = self::php(['-r', self::settingsPhp(['REQUEST_URI' => '/_colony/health'])], ['COLONY_CODEBASE' => 'default']);
    self::assertSame(255, $code, 'the CLI throws for an unknown site');
    self::assertStringContainsString('Unknown site.', $out);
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
    self::assertStringContainsStringIgnoringCase('Content-Type: text/plain', $out);
    self::assertStringEndsWith("\r\n\r\nok\n", $out);

    $env['REQUEST_URI'] = '/';
    $env['HTTP_HOST'] = 'nope.example.com';
    $p = proc_open([$cgi], [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes, NULL, $env);
    self::assertIsResource($p);
    $out = (string) stream_get_contents($pipes[1]);
    fclose($pipes[1]);
    fclose($pipes[2]);
    proc_close($p);
    self::assertStringContainsString('Status: 503', $out, 'no registry secret: unavailable, not a crash page');
  }

  public function testSettingsScopeWithOneSite(): void {
    // A whole settings.php run on the CLI (drush) against an unreachable
    // registry: the drop-in throws rather than serving defaults.
    [$code, $out] = self::php(['-r', self::settingsPhp(['HTTP_HOST' => 'blog.example.com'])], [
      'COLONY_CODEBASE' => 'default',
      'COLONY_SECRETS_DIR' => '/nonexistent',
    ]);
    self::assertSame(255, $code);
    self::assertStringContainsString('Colony registry unavailable.', $out);
    self::assertStringNotContainsString('colony_registry_ro', $out, 'no secret names in the output');
  }

}
