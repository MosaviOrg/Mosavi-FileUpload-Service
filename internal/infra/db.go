package infra

import (
	"context"
	"net"
	"net/url"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/ent"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/pkg/log"
	_ "github.com/lib/pq"
)

type MossDBClient struct {
	Client *ent.Client
}

type Config struct {
	Addr string `toml:"addr"`
	User string `toml:"user"`
	Pass string `toml:"pass"`
	Name string `toml:"name"`
}

// NewMossDBClient creates and returns a MossDBClient instance
func NewMossDBClient(config config.Env) *MossDBClient {
	if !config.Remote.ShouldUseDatabase() {
		log.Info("Remote API mode enabled, skipping database initialization")
		return nil
	}
	client := NewClient(config, config.Sql.Path)
	return &MossDBClient{client}
}

// postgresDSN builds the connection URL of the PostgreSQL database. Every part is escaped (url.UserPassword, url.Values),
// so a user name or password with reserved characters (@ / ? % : # and so on) reaches the server unchanged and never
// makes the URL unparsable (net/url would quote the whole URL, password included, in its parse error).
func postgresDSN(c config.DB, schema string) string {
	q := url.Values{}
	if c.SSLMode != "" {
		q.Set("sslmode", c.SSLMode)
	}
	if c.Timezone != "" {
		q.Set("timezone", c.Timezone)
	}
	if schema != "" {
		q.Set("search_path", schema)
	}
	host := c.Host
	if c.Port != "" {
		host = net.JoinHostPort(c.Host, c.Port)
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.User, c.Password),
		Host:     host,
		Path:     "/" + c.Name,
		RawQuery: q.Encode(),
	}
	return u.String()
}

func NewClient(config config.Env, schema string) *ent.Client {
	envSql := config.Sql

	dsn := postgresDSN(envSql, schema)
	// The dsn is not logged: it contains the user name and the plaintext password.
	log.Infof("connecting to PostgreSQL: database=%q, sslmode=%q", envSql.Name, envSql.SSLMode)
	drv, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("failed to open the database connection: %s", log.SafeErr(err))
	}
	db := drv.DB()
	db.SetMaxOpenConns(100)
	db.SetMaxIdleConns(50)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(30 * time.Minute)
	client := ent.NewClient(ent.Driver(drv))
	log.Info("migrating the database schema")
	// Migrate / initialize the database schema
	if err := client.Schema.Create(context.Background()); err != nil {
		log.Fatalf("failed to migrate the database schema: %s", log.SafeErr(err))
	}
	log.Info("database schema up to date")
	return client
}

// CheckDatabaseConnection tests whether the database connection is alive
func CheckDatabaseConnection(mossDB *MossDBClient) error {
	if mossDB == nil || mossDB.Client == nil {
		log.Debug("database client is not configured; skipping connection check")
		return nil
	}
	// Run a simple query to check the database connection; the caller logs a failure.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := mossDB.Client.MossAwsFileInfo.Query().Limit(1).All(ctx)
	return err
}
