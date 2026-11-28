CREATE FUNCTION automation_collection_occurrence(
    schedule jsonb, active_since timestamptz, observed_at timestamptz, last_date date, upcoming boolean
)
RETURNS TABLE(local_date date, scheduled_for timestamptz)
LANGUAGE plpgsql STABLE SET search_path = pg_catalog AS $$
DECLARE
    frequency text := schedule->>'frequency';
    period integer := (schedule->>'every')::integer;
    starts_on date := (schedule->>'startDate')::date;
    ends_on date := COALESCE((schedule->>'endDate')::date, DATE '9999-12-31');
    at_time time := (schedule->>'localTime')::time;
    zone_name text := schedule->>'timeZone';
    month_day integer := (schedule->>'monthDay')::integer;
    anchor_day date;
    earliest date;
    latest date;
    first_period integer;
    last_period integer;
    offset_index integer;
    direction integer;
    remaining integer;
    anchor_month integer;
    offset_month integer;
    month_start date;
    month_end date;
    candidate_date date;
    candidate_instant timestamptz;
BEGIN
    IF active_since IS NULL OR observed_at IS NULL THEN
        RETURN;
    END IF;

    -- Include adjacent civil dates around UTC boundaries, then compare the
    -- resolved instants. PostgreSQL applies the configured zone's DST rules.
    earliest := GREATEST(starts_on, last_date + 1,
        (active_since AT TIME ZONE zone_name)::date - 1,
        CASE WHEN upcoming THEN (observed_at AT TIME ZONE zone_name)::date - 1 END);
    latest := LEAST(ends_on, CASE WHEN NOT upcoming THEN (observed_at AT TIME ZONE zone_name)::date + 1 END);
    IF earliest > latest THEN
        RETURN;
    END IF;

    IF frequency = 'month' THEN
        anchor_month := EXTRACT(YEAR FROM starts_on)::integer * 12 + EXTRACT(MONTH FROM starts_on)::integer - 1;
        first_period := (EXTRACT(YEAR FROM earliest)::integer * 12 + EXTRACT(MONTH FROM earliest)::integer
            - 1 - anchor_month + period - 1) / period;
        last_period := (EXTRACT(YEAR FROM latest)::integer * 12 + EXTRACT(MONTH FROM latest)::integer
            - 1 - anchor_month) / period;
        -- Month lengths repeat over 4,800 Gregorian months. Check at most
        -- one full cycle plus the possibly clipped boundary periods.
        remaining := 4800 / gcd(4800, period) + 2;
    ELSE
        anchor_day := starts_on;
        IF frequency = 'week' THEN
            anchor_day := starts_on + (schedule->>'weekday')::integer - EXTRACT(ISODOW FROM starts_on)::integer;
            period := period * 7;
        END IF;
        first_period := GREATEST(0, ceil((earliest - anchor_day)::numeric / period)::integer);
        last_period := floor((latest - anchor_day)::numeric / period)::integer;
        -- A daily/weekly candidate can miss only the adjacent boundary days.
        remaining := 4;
    END IF;

    offset_index := CASE WHEN upcoming THEN first_period ELSE last_period END;
    direction := CASE WHEN upcoming THEN 1 ELSE -1 END;
    WHILE offset_index BETWEEN first_period AND last_period AND remaining > 0 LOOP
        IF frequency = 'month' THEN
            offset_month := anchor_month + offset_index * period;
            month_start := make_date(offset_month / 12, offset_month % 12 + 1, 1);
            month_end := (month_start + INTERVAL '1 month')::date - 1;
            candidate_date := CASE WHEN month_day = -1 THEN month_end
                WHEN month_start + month_day - 1 <= month_end THEN month_start + month_day - 1 END;
        ELSE
            candidate_date := anchor_day + offset_index * period;
        END IF;

        IF candidate_date BETWEEN earliest AND latest THEN
            candidate_instant := (candidate_date + at_time) AT TIME ZONE zone_name;
            IF candidate_instant >= GREATEST(active_since, TIMESTAMPTZ '0001-01-01 00:00:00+00')
                AND candidate_instant < TIMESTAMPTZ '10000-01-01 00:00:00+00'
                AND (CASE WHEN upcoming THEN candidate_instant >= observed_at ELSE candidate_instant <= observed_at END) THEN
                RETURN QUERY SELECT candidate_date, candidate_instant;
                RETURN;
            END IF;
        END IF;

        offset_index := offset_index + direction;
        remaining := remaining - 1;
    END LOOP;
END;
$$;
