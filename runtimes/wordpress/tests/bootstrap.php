<?php

declare(strict_types=1);

// Load the drop-in's functions without booting it.
const COLONY_NO_BOOT = TRUE;
require __DIR__ . '/../vendor/autoload.php';
require __DIR__ . '/../colony-wp-config.php';
require __DIR__ . '/Responded.php';
require __DIR__ . '/Fixtures.php';
