<?php

/**
 * @file
 * Fails unless the clover report shows every statement covered:
 * php tests/coverage-check.php coverage.xml [minimum percent, default 100].
 */

declare(strict_types=1);

$file = $argv[1] ?? 'coverage.xml';
$min = (float) ($argv[2] ?? '100');
$xml = simplexml_load_file($file);
if ($xml === FALSE) {
  fwrite(STDERR, "cannot read $file\n");
  exit(1);
}
$metrics = $xml->project->metrics;
$total = (int) $metrics['statements'];
$covered = (int) $metrics['coveredstatements'];
$pct = $total === 0 ? 100.0 : 100.0 * $covered / $total;
echo 'drop-in coverage: ' . number_format($pct, 1) . "% ($covered/$total statements, gate " . number_format($min, 1) . "%)\n";
if ($pct + 1e-9 < $min) {
  $uncovered = $xml->xpath('//line[@type="stmt"][@count="0"]');
  foreach (is_array($uncovered) ? $uncovered : [] as $line) {
    fwrite(STDERR, "  uncovered: line {$line['num']}\n");
  }
  exit(1);
}
