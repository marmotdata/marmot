<?php
// Mints the API token the test uses, for the admin account BookStack creates on install, through BookStack's own models so the secret is hashed the way the API checks it. Run with: php /fixture/token.php <token_id> <secret>. Running it again with the same id changes nothing.
require '/app/www/vendor/autoload.php';
$app = require '/app/www/bootstrap/app.php';
$app->make(Illuminate\Contracts\Console\Kernel::class)->bootstrap();

[$script, $tokenId, $secret] = $argv;
$admin = \BookStack\Users\Models\User::query()->where('email', 'admin@admin.com')->firstOrFail();
if (!\BookStack\Api\ApiToken::query()->where('token_id', $tokenId)->exists()) {
    \BookStack\Api\ApiToken::forceCreate([
        'name' => 'marmot e2e',
        'token_id' => $tokenId,
        'secret' => \Illuminate\Support\Facades\Hash::make($secret),
        'user_id' => $admin->id,
        'expires_at' => '2099-12-31',
    ]);
}
echo "ok\n";
