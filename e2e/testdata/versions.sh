php -r 'echo "php ", PHP_VERSION, "\n";'
echo "node $(node -v)"
echo "bun $(bun --version)"
composer --version 2>/dev/null | head -1 | cut -d' ' -f1-3
psql --version
valkey-server --version | cut -d' ' -f1-3
php -m | grep -E '^(pdo_pgsql|pgsql|redis)$'
