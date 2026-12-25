<?php

// The guard of rig, loaded before every PHP program through auto_prepend_file.
// It makes the program use the data of the checkout it belongs to, whatever the
// environment says, and keeps test runs away from development data. rig writes
// this file: changes are lost.

(static function (): void {
    $fail = static function (string $message): void {
        if (defined('STDERR')) {
            fwrite(STDERR, "rig: $message\n");
        } else {
            error_log("rig: $message");
            http_response_code(500);
            echo "rig: $message\n";
        }
        exit(1);
    };
    $set = static function (string $name, string $value): void {
        putenv("$name=$value");
        $_ENV[$name] = $value;
        $_SERVER[$name] = $value;
    };
    $matches = static function (array $patterns, string $name): bool {
        foreach ($patterns as $pattern) {
            if ($pattern === $name) {
                return true;
            }
            if (substr($pattern, -1) === '*' && strncmp($name, $pattern, strlen($pattern) - 1) === 0) {
                return true;
            }
        }
        return false;
    };
    $strip = static function (array $patterns) use ($matches): void {
        foreach (array_keys(getenv() + $_ENV + $_SERVER) as $name) {
            if ($matches($patterns, (string) $name)) {
                putenv((string) $name);
                unset($_ENV[$name], $_SERVER[$name]);
            }
        }
    };
    $read = static function (string $file): ?array {
        if (!is_file($file)) {
            return null;
        }
        $data = json_decode((string) file_get_contents($file), true);
        return is_array($data) ? $data : null;
    };

    // Without these the guard cannot tell what is about to run.
    if (PHP_SAPI === 'cli' && !isset($_SERVER['argv'])) {
        $fail('PHP hides its arguments from the guard; leave variables_order and register_argc_argv as they are');
    }

    // The application is where the script is, or else where it was started. It
    // is the top of a checkout: a rig.toml further down is just a file. A
    // package in vendor is not an application of its own, though a checkout may
    // itself be in a directory of that name.
    $find = static function (string $dir): ?string {
        $tops = [];
        while (true) {
            if (file_exists("$dir/.git")) {
                $tops[] = $dir;
            }
            if (dirname($dir) === $dir) {
                break;
            }
            $dir = dirname($dir);
        }
        $i = 0;
        while (isset($tops[$i + 1])
            && strpos('/' . ltrim(substr($tops[$i], strlen($tops[$i + 1])), '/') . '/', '/vendor/') !== false) {
            $i++;
        }
        return $tops[$i] ?? null;
    };
    // A checkout of rig stays one while it has no rig.toml, as on a branch
    // without one.
    $known = static function (?string $root): bool {
        return $root !== null && (is_file("$root/rig.toml")
            || is_file(__DIR__ . '/checkouts/' . hash('sha256', $root) . '.json'));
    };
    $argv = array_values((array) ($_SERVER['argv'] ?? []));
    if (PHP_SAPI !== 'cli') {
        $argv = [];
    }
    // "php -H" leaves SCRIPT_FILENAME empty.
    $script = (string) (($_SERVER['SCRIPT_FILENAME'] ?? '') ?: ($argv[0] ?? ''));
    $real = $script === '' ? false : realpath($script);
    $root = $real === false ? null : $find(dirname($real));
    $cwd = getcwd();
    $here = $cwd === false ? null : $find(realpath($cwd) ?: $cwd);
    // A tool from elsewhere works on where it was started. A checkout nested in
    // that one is an application of its own, set up or not.
    if ($root === null || (!$known($root) && $known($here) && strncmp("$root/", "$here/", strlen($here) + 1) !== 0)) {
        $root = $here;
    }

    // What a shell inherited from another checkout is not for this program.
    $from = getenv('RIG_ROOT');
    if ($from !== false && $from !== $root) {
        $strip(array_filter(explode(',', (string) getenv('RIG_MANAGED'))));
    }
    if ($root === null) {
        return;
    }
    $record = $read(__DIR__ . '/checkouts/' . hash('sha256', $root) . '.json');
    // Another checkout may be where the recorded one was. Its variables are not
    // for this one.
    if ($record !== null) {
        $git = "$root/.git";
        if (is_file($git)) {
            $line = trim((string) file_get_contents($git));
            $git = strncmp($line, 'gitdir: ', 8) === 0 ? substr($line, 8) : '';
            if ($git !== '' && $git[0] !== '/') {
                $git = "$root/$git";
            }
        }
        $marker = is_file("$git/rig/guard-id") ? trim((string) file_get_contents("$git/rig/guard-id")) : '';
        if ($marker === '' || $marker !== ($record['marker'] ?? '')) {
            $strip($record['managed'] ?? []);
            $record = null;
        }
    }
    if ($record !== null && $record['off']) {
        return;
    }
    $rules = $record['tests'] ?? $read(__DIR__ . '/rules.json');
    if ($rules === null) {
        $fail('the guard has no rules; run `rig env` in ' . $root);
    }

    // How was PHP started?
    // Laravel's commands are found whatever their case.
    $program = strtolower((string) preg_replace('/\.(php|phar)$/i', '', basename($script)));
    $command = null;
    $testingEnv = getenv('APP_ENV') === 'testing';
    for ($i = 1; $i < count($argv); $i++) {
        $arg = (string) $argv[$i];
        if ($arg === '--env=testing' || ($arg === '--env' && ($argv[$i + 1] ?? '') === 'testing')) {
            $testingEnv = true;
        }
        if ($arg === '--env') {
            $i++;
        } elseif ($command === null && $arg !== '' && $arg[0] !== '-') {
            $command = strtolower($arg);
        }
    }
    // Commands may be shortened, as in "artisan tes".
    $names = static function (array $list) use ($command): bool {
        foreach ($list as $name) {
            if ($command === null) {
                return false;
            }
            if ($command === $name || strncmp($command, "$name:", strlen($name) + 1) === 0) {
                return true;
            }
            if (strlen($command) >= 2 && strncmp($name, $command, strlen($command)) === 0) {
                return true;
            }
        }
        return false;
    };
    if ($names($rules['refused'][$program] ?? [])) {
        $fail("`$program $command` is not supported yet: it would use the development data");
    }
    $testing = getenv('RIG_TESTING') !== false || $testingEnv
        || in_array($program, $rules['scripts'] ?? [], true)
        || $names($rules['commands'][$program] ?? []);

    if ($record === null || !$record['provisioned']) {
        if ($testing) {
            $fail("$root is not set up, so its tests have no database of their own; run `rig up` there");
        }
        return;
    }
    $strip($record['managed']);
    foreach ($record['env'] as $name => $value) {
        $set($name, $value);
    }
    if (!$testing) {
        return;
    }
    if ($rules['refusal'] !== '') {
        $fail($rules['refusal']);
    }

    // What the test configuration forces would apply after this.
    $given = [];
    for ($i = 1; $i < count($argv); $i++) {
        $arg = (string) $argv[$i];
        // PHPUnit takes a long option shortened, as in "--conf".
        [$option, $value] = explode('=', $arg, 2) + [1 => null];
        if ($arg === '-c' || (strlen($option) > 2 && strncmp('--configuration', $option, strlen($option)) === 0)) {
            $given[] = $value ?? (string) ($argv[$i + 1] ?? '');
        } elseif (strncmp($arg, '-c', 2) === 0 && strlen($arg) > 2) {
            $given[] = ltrim(substr($arg, 2), '=');
        }
    }
    $files = [];
    foreach ($given as $path) {
        // What cannot be read here may still be read by the test runner.
        if (is_dir($path)) {
            foreach ($rules['configFiles'] as $name) {
                if (is_file("$path/$name")) {
                    $files[] = "$path/$name";
                    break;
                }
            }
        } elseif (is_file($path)) {
            $files[] = $path;
        } else {
            $fail("cannot check the test configuration '$path': it is not a file");
        }
    }
    foreach (array_unique([$cwd ?: $root, $root]) as $dir) {
        foreach ($rules['configFiles'] as $name) {
            if (is_file("$dir/$name")) {
                $files[] = "$dir/$name";
                break;
            }
        }
    }
    foreach ($files as $file) {
        if (!function_exists('simplexml_load_file')) {
            $fail("cannot check $file: the PHP extension simplexml is missing");
        }
        $previous = libxml_use_internal_errors(true);
        $xml = simplexml_load_file($file);
        libxml_clear_errors();
        libxml_use_internal_errors($previous);
        if ($xml === false) {
            $fail("cannot check $file: it is not valid XML");
        }
        foreach ($xml->php as $php) {
            foreach ($php->env as $entry) {
                $forced = !in_array(strtolower((string) $entry['force']), ['', 'false', '0'], true);
                if ($forced && $matches($rules['unforced'], (string) $entry['name'])) {
                    $fail("$file forces {$entry['name']}, which would send tests past rig; remove force=\"true\"");
                }
            }
            foreach ($php->server as $entry) {
                if ($matches($rules['unforced'], (string) $entry['name'])) {
                    $fail("$file sets {$entry['name']} with <server>, which would send tests past rig; use <env>");
                }
            }
        }
    }

    foreach ($record['testEnv'] as $name => $value) {
        $set($name, $value);
    }
    foreach ($record['noCache'] as $name => $path) {
        if (is_file($path)) {
            unlink($path);
        }
        $set($name, $path);
    }
    // Programs that this one starts belong to the test run.
    $set('RIG_TESTING', '1');
})();
