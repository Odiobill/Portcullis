-- Optional direct-client identity header; existing services remain unchanged.
ALTER TABLE services ADD COLUMN client_ip_header TEXT;
ALTER TABLE services ADD CONSTRAINT services_client_ip_header_check CHECK (
 client_ip_header IS NULL OR (
  service_type = 'proxy' AND client_ip_header ~ '^[A-Za-z][A-Za-z0-9-]{0,126}$'
 )
);
