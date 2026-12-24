-- Migration: 043_add_subscription_nodes_traffic_reset_done (DOWN)
ALTER TABLE subscription_nodes DROP COLUMN traffic_reset_done;
