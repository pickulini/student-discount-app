ALTER TABLE orders ADD COLUMN ticket_token UUID NOT NULL DEFAULT gen_random_uuid();
CREATE UNIQUE INDEX orders_ticket_token_idx ON orders (ticket_token);
