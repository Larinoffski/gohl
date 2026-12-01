# Sends one usage event to metering. Standard library only.
# Usage: METERING_URL=http://host:8080 METERING_TOKEN=... ruby client.rb TENANT METER QUANTITY
require "json"
require "net/http"
require "securerandom"
require "time"

URL = URI(ENV.fetch("METERING_URL") + "/v1/events")
TOKEN = ENV.fetch("METERING_TOKEN")
ATTEMPTS = 5 # at most 5 tries, 3 s each

# Call this when the business event happens, not when the send is retried.
def new_event(tenant, meter, quantity)
  { event_id: SecureRandom.uuid, tenant_id: tenant, meter: meter, quantity: quantity,
    occurred_at: Time.now.utc.iso8601 }
end

# Exponential, with jitter, when the server gave no Retry-After.
def backoff(attempt) = [30, 2**attempt].min * rand(0.5..1.0)

def send_event(event)
  body = JSON.generate(events: [event]) # the same body, the same event_id, on every try
  (1..ATTEMPTS).each do |attempt|
    begin
      res = Net::HTTP.start(URL.host, URL.port, open_timeout: 3, read_timeout: 3) do |http|
        http.post(URL.path, body, "Authorization" => "Bearer #{TOKEN}", "Content-Type" => "application/json")
      end
      return res.body if res.is_a?(Net::HTTPSuccess)
      raise "HTTP #{res.code}: #{res.body}" if res.code.to_i < 500 || attempt == ATTEMPTS # 4xx is not retried
      delay = res["Retry-After"] ? res["Retry-After"].to_i.clamp(1, 30) : backoff(attempt)
    rescue Net::OpenTimeout, Net::ReadTimeout, SystemCallError, IOError
      raise if attempt == ATTEMPTS
      delay = backoff(attempt)
    end
    sleep delay
  end
end

puts send_event(new_event(ARGV[0], ARGV[1], Integer(ARGV[2]))) if $PROGRAM_NAME == __FILE__
