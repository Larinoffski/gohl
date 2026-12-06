<?php
// Sends one usage event to metering. Standard library only.
// Usage: METERING_URL=http://host:8080 METERING_TOKEN=... php client.php TENANT METER QUANTITY
const ATTEMPTS = 5; // at most 5 tries, 3 s each

// Call this when the business event happens, not when the send is retried.
function new_event(string $tenant, string $meter, int $quantity): array {
    $b = random_bytes(16);
    $b[6] = chr(ord($b[6]) & 0x0f | 0x40); // UUID version 4
    $b[8] = chr(ord($b[8]) & 0x3f | 0x80);
    return ['event_id' => vsprintf('%s%s-%s-%s-%s-%s%s%s', str_split(bin2hex($b), 4)),
            'tenant_id' => $tenant, 'meter' => $meter, 'quantity' => $quantity,
            'occurred_at' => gmdate('Y-m-d\TH:i:s\Z')];
}

function send_event(array $event): string {
    $ctx = stream_context_create(['http' => ['method' => 'POST', 'timeout' => 3, 'ignore_errors' => true,
        'header' => "Authorization: Bearer " . getenv('METERING_TOKEN') . "\r\nContent-Type: application/json",
        'content' => json_encode(['events' => [$event]])]]); // the same body, the same event_id, on every try
    for ($attempt = 1; ; $attempt++) {
        $body = @file_get_contents(getenv('METERING_URL') . '/v1/events', false, $ctx);
        $headers = http_get_last_response_headers() ?? [];
        $status = $body === false ? 0 : (int) substr($headers[0], 9, 3);
        if ($status === 200) return $body;
        if (($status !== 0 && $status < 500) || $attempt === ATTEMPTS) { // 4xx is not retried
            throw new RuntimeException("HTTP $status: $body");
        }
        $delay = min(30, 2 ** $attempt) * mt_rand(500, 1000) / 1000; // backoff with jitter, unless Retry-After is given
        foreach ($headers as $h) if (stripos($h, 'Retry-After:') === 0) $delay = max(1, min(30, (int) substr($h, 12)));
        usleep((int) ($delay * 1e6));
    }
}

echo trim(send_event(new_event($argv[1], $argv[2], (int) $argv[3]))), "\n";
