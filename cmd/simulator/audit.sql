-- One MVCC snapshot per audit. Scope to the newly provisioned customer cohort.
WITH cohort AS (SELECT * FROM orders WHERE customer_id=ANY($1)),
 holds AS (SELECT f.* FROM offers f JOIN cohort o ON f.order_id=o.id),
 history AS (SELECT e.*,lag(e.status) OVER w AS prev,row_number() OVER w AS seq
   FROM order_events e JOIN cohort o ON o.id=e.order_id
   WINDOW w AS (PARTITION BY order_id ORDER BY e.version)),
 spans AS (SELECT *,lag(coalesce(closed_at,'infinity')) OVER
   (PARTITION BY rider_id,slot_no ORDER BY issued_at,id) AS prev_end FROM offers),
 work AS (SELECT b.* FROM outbox b JOIN cohort o ON o.id=b.order_id WHERE consumed_at IS NULL),
 faults AS (
 SELECT 'duplicate acceptance' reason FROM holds WHERE accepted_at IS NOT NULL GROUP BY order_id HAVING count(*)>1
 UNION ALL SELECT 'duplicate hold' FROM holds WHERE closed_at IS NULL GROUP BY order_id HAVING count(*)>1
 UNION ALL SELECT 'overlap or deadline' FROM spans WHERE order_id IN (SELECT id FROM cohort)
   AND (issued_at<prev_end OR accepted_at>=expires_at OR accepted_at<issued_at)
 UNION ALL SELECT 'capacity' FROM offers f WHERE closed_at IS NULL AND rider_id IN (SELECT rider_id FROM holds)
   GROUP BY rider_id HAVING count(*)>(SELECT count(*) FROM rider_slots s WHERE s.rider_id=f.rider_id)
 UNION ALL SELECT 'invalid reservation' FROM holds h JOIN cohort o ON o.id=h.order_id
   WHERE NOT EXISTS(SELECT FROM payments p WHERE p.order_id=o.id AND p.amount=o.total)
   OR NOT EXISTS(SELECT FROM rider_slots s WHERE (s.rider_id,s.slot_no)=(h.rider_id,h.slot_no))
   OR (h.state='PENDING' AND o.status!='READY') OR (h.state='ASSIGNED' AND o.status NOT IN ('READY','PICKED_UP'))
   OR (h.state='COMPLETED' AND o.status!='DELIVERED')
   OR (h.accepted_at IS NOT NULL AND NOT EXISTS(SELECT FROM order_events e WHERE e.order_id=o.id AND e.kind='ASSIGNED' AND e.actor_id=h.rider_id))
 UNION ALL SELECT 'stranded' FROM cohort o WHERE status='READY'
   AND NOT EXISTS(SELECT FROM offers WHERE order_id=o.id AND closed_at IS NULL)
   AND NOT EXISTS(SELECT FROM work WHERE order_id=o.id AND generation=o.dispatch_generation AND dead_at IS NULL)
 UNION ALL SELECT 'assignment missing' FROM cohort o WHERE status IN ('PICKED_UP','DELIVERED')
   AND NOT EXISTS(SELECT FROM offers WHERE order_id=o.id AND accepted_at IS NOT NULL)
 UNION ALL SELECT 'event duplication' FROM history WHERE kind IN ('PLACED','PAID','ACCEPTED','READY','ASSIGNED','PICKED_UP','DELIVERED')
   GROUP BY order_id,kind HAVING count(*)>1
 UNION ALL SELECT 'payment' FROM cohort o WHERE
   (SELECT count(*) FROM payments WHERE order_id=o.id)<>(SELECT count(*) FROM order_events WHERE order_id=o.id AND kind='PAID')
   OR (status IN ('ACCEPTED','READY','PICKED_UP','DELIVERED') AND NOT EXISTS(SELECT FROM payments WHERE order_id=o.id))
 UNION ALL SELECT 'route membership' FROM routes r
 LEFT JOIN route_stops s ON s.route_id=r.id
 LEFT JOIN offers f ON f.order_id=s.order_id AND f.accepted_at IS NOT NULL
 GROUP BY r.id HAVING count(s.order_id)<>2 OR count(f.id)<>2
 OR NOT bool_and(f.rider_id=r.rider_id AND (s.released_at IS NULL)=(r.closed_at IS NULL)
 AND (r.closed_at IS NOT NULL OR f.state='ASSIGNED'))
 UNION ALL SELECT 'missing route' FROM holds h WHERE paired_order_id IS NOT NULL AND accepted_at IS NOT NULL
 AND NOT EXISTS(SELECT FROM route_stops a JOIN route_stops b USING(route_id)
 WHERE a.order_id=h.order_id AND b.order_id=h.paired_order_id)
 UNION ALL SELECT 'history head' FROM cohort o WHERE NOT EXISTS(SELECT FROM order_events e WHERE e.order_id=o.id AND e.version=o.version AND e.status=o.status)
 UNION ALL SELECT 'transition or actor' FROM history e JOIN cohort o ON o.id=e.order_id
   WHERE seq<>e.version OR NOT coalesce(CASE e.kind
    WHEN 'PLACED' THEN seq=1 AND e.status='PLACED' AND actor_id=o.customer_id
    WHEN 'PAID' THEN prev='PLACED' AND e.status=prev
    WHEN 'ACCEPTED' THEN prev='PLACED' AND e.status=e.kind AND actor_id=o.restaurant_id AND EXISTS(SELECT FROM order_events p WHERE p.order_id=e.order_id AND p.kind='PAID' AND p.version<e.version)
    WHEN 'READY' THEN prev='ACCEPTED' AND e.status=e.kind AND actor_id=o.restaurant_id
    WHEN 'ASSIGNED' THEN prev='READY' AND e.status=prev AND EXISTS(SELECT FROM offers WHERE order_id=o.id AND rider_id=e.actor_id AND accepted_at IS NOT NULL)
    WHEN 'PICKED_UP' THEN prev='READY' AND e.status=e.kind AND EXISTS(SELECT FROM order_events a WHERE a.order_id=o.id AND a.kind='ASSIGNED' AND a.actor_id=e.actor_id AND a.version<e.version)
    WHEN 'DELIVERED' THEN prev='PICKED_UP' AND e.status=e.kind AND EXISTS(SELECT FROM offers WHERE order_id=o.id AND rider_id=e.actor_id AND state='COMPLETED')
    ELSE e.kind IN ('NO_RIDER','SEARCH_RESUMED') AND prev='READY' AND e.status=prev END,false)
 )
 SELECT (SELECT jsonb_object_agg(reason,n) FROM (SELECT reason,count(*) n FROM faults GROUP BY reason) v),
 (SELECT count(*) FROM work),
 greatest(0,(SELECT extract(epoch FROM statement_timestamp()-min(due_at))*1000 FROM work))::bigint,
 (SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'),
 (SELECT count(*) FROM holds WHERE closed_at IS NULL),(SELECT count(*) FROM holds WHERE state='EXPIRED')
