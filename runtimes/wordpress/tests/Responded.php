<?php

declare(strict_types=1);

namespace Colony\Tests;

/** A response colony_wp_main asked for (instead of ending the process). */
final class Responded extends \RuntimeException {

  public function __construct(public readonly int $status, public readonly string $body) {
    parent::__construct("responded $status");
  }

}
