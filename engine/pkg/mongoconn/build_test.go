// cspell:ignore mongoconn connstring gomaxprocs TLSCA SSLCA SECONDARYPREFERRED zzfake
// cspell:ignore Mechan

package mongoconn_test

import (
	"context"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/megalomania428/mega-doub/engine/pkg/mongoconn"
)

// builtView is the part of Built and of its options that the tests compare.
type builtView struct {
	AppName                string
	ConnectionString       string
	Original               string
	Hosts                  []string
	ReplicaSetName         string
	Direct                 bool
	Username               string
	Password               string
	Source                 string
	Mechanism              string
	UseSSL                 bool
	SSLCAFile              string
	TLSInsecure            bool
	Timeout                int
	ServerSelectionTimeout int
	TCPKeepAliveSeconds    int
	Compressors            string
	Mode                   string
	Through                string
	ReadPreference         string
	ConnReadPreference     string
	Address                string
}

// view returns the view of b. The fields of the parts of the options are read as the
// promoted fields of ToolOptions.
func view(b *mongoconn.Built) builtView {
	tool := b.Tool
	return builtView{
		AppName:                tool.AppName,
		ConnectionString:       tool.ConnectionString,
		Original:               tool.ConnString.Original,
		Hosts:                  tool.ConnString.Hosts,
		ReplicaSetName:         tool.ReplicaSetName,
		Direct:                 tool.Direct,
		Username:               tool.Username,
		Password:               tool.Password,
		Source:                 tool.Source,
		Mechanism:              tool.Mechanism,
		UseSSL:                 tool.UseSSL,
		SSLCAFile:              tool.SSLCAFile,
		TLSInsecure:            tool.TLSInsecure,
		Timeout:                tool.Timeout,
		ServerSelectionTimeout: tool.ServerSelectionTimeout,
		TCPKeepAliveSeconds:    tool.TCPKeepAliveSeconds,
		Compressors:            tool.Compressors,
		Mode:                   tool.ReadPreference.Mode().String(),
		Through:                b.Through,
		ReadPreference:         b.ReadPreference,
		ConnReadPreference:     tool.ConnString.ReadPreference,
		Address:                b.Address,
	}
}

func TestConfig_Build(t *testing.T) {
	type args struct {
		kind string
		opts []mongoconn.Option
	}
	tests := []struct {
		name    string
		c       mongoconn.Config
		args    args
		want    builtView
		wantErr string
	}{
		{
			name: "defaults with local",
			c:    mongoconn.Config{},
			args: args{kind: "local"},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://127.0.0.1:27017/",
				Original:            "mongodb://127.0.0.1:27017/",
				Hosts:               []string{"127.0.0.1:27017"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				Address:             "mongodb://127.0.0.1:27017/?readPreference=secondary",
			},
		},
		{
			name: "ssh without through",
			c:    mongoconn.Config{},
			args: args{kind: "ssh"},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://127.0.0.1:27017/",
				Original:            "mongodb://127.0.0.1:27017/",
				Hosts:               []string{"127.0.0.1:27017"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "tunnel",
				ReadPreference:      "secondary",
				Address:             "mongodb://127.0.0.1:27017/?readPreference=secondary",
			},
		},
		{
			name: "ssh with direct",
			c:    mongoconn.Config{Through: ptr("direct")},
			args: args{kind: "ssh"},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://127.0.0.1:27017/",
				Original:            "mongodb://127.0.0.1:27017/",
				Hosts:               []string{"127.0.0.1:27017"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				Address:             "mongodb://127.0.0.1:27017/?readPreference=secondary",
			},
		},
		{
			name: "two hosts with replica set",
			c:    mongoconn.Config{Hosts: []string{"db1:1", "db2:2"}, ReplicaSet: ptr("rs0")},
			args: args{kind: "local"},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://db1:1,db2:2/?replicaSet=rs0",
				Original:            "mongodb://db1:1,db2:2/?replicaSet=rs0",
				Hosts:               []string{"db1:1", "db2:2"},
				ReplicaSetName:      "rs0",
				Direct:              false,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				Address:             "mongodb://db1:1,db2:2/?replicaSet=rs0&readPreference=secondary",
			},
		},
		{
			name: "user with password",
			c:    mongoconn.Config{User: ptr("fake-user"), Password: "test:password"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:password": "fake-password"}),
			}},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://127.0.0.1:27017/",
				Original:            "mongodb://127.0.0.1:27017/",
				Hosts:               []string{"127.0.0.1:27017"},
				Direct:              true,
				Username:            "fake-user",
				Password:            "fake-password",
				Source:              "admin",
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				Address: "mongodb://fake-user@127.0.0.1:27017/?authSource=admin&" +
					"readPreference=secondary",
			},
		},
		{
			name: "tls with ca",
			c:    mongoconn.Config{TLS: ptr(true), TLSCA: ptr("/etc/ssl/certs/mongo-ca.pem")},
			args: args{kind: "local"},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://127.0.0.1:27017/",
				Original:            "mongodb://127.0.0.1:27017/",
				Hosts:               []string{"127.0.0.1:27017"},
				Direct:              true,
				UseSSL:              true,
				SSLCAFile:           "/etc/ssl/certs/mongo-ca.pem",
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				Address:             "mongodb://127.0.0.1:27017/?tls=true&readPreference=secondary",
			},
		},
		{
			name: "read preference nearest",
			c:    mongoconn.Config{ReadPreference: ptr("nearest")},
			args: args{kind: "local"},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://127.0.0.1:27017/",
				Original:            "mongodb://127.0.0.1:27017/",
				Hosts:               []string{"127.0.0.1:27017"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "nearest",
				Through:             "direct",
				ReadPreference:      "nearest",
				Address:             "mongodb://127.0.0.1:27017/?readPreference=nearest",
			},
		},
		{
			name: "uri with parameters",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-pw@h1:1,h2:2/?replicaSet=rs0&readPreference=secondaryPreferred&tls=true&" +
					"tlsCAFile=/etc/ssl/ca.pem&tlsInsecure=true&connectTimeoutMS=1500&" +
					"serverSelectionTimeoutMS=500&authSource=admin"}),
			}},
			want: builtView{
				AppName: mongoconn.AppName,
				ConnectionString: "mongodb://h1:1,h2:2/?replicaSet=rs0&readPreference=" +
					"secondaryPreferred&tls=true&tlsCAFile=/etc/ssl/ca.pem&tlsInsecure=true&" +
					"connectTimeoutMS=1500&serverSelectionTimeoutMS=500&authSource=admin",
				Original: "mongodb://h1:1,h2:2/?replicaSet=rs0&readPreference=" +
					"secondaryPreferred&tls=true&tlsCAFile=/etc/ssl/ca.pem&tlsInsecure=true&" +
					"connectTimeoutMS=1500&serverSelectionTimeoutMS=500&authSource=admin",
				Hosts:                  []string{"h1:1", "h2:2"},
				ReplicaSetName:         "rs0",
				Direct:                 false,
				Username:               "fake-user",
				Password:               "fake-pw",
				Source:                 "admin",
				UseSSL:                 true,
				SSLCAFile:              "/etc/ssl/ca.pem",
				TLSInsecure:            true,
				Timeout:                2,
				ServerSelectionTimeout: 1,
				TCPKeepAliveSeconds:    30,
				Compressors:            "none",
				Mode:                   "secondaryPreferred",
				Through:                "direct",
				ReadPreference:         "secondaryPreferred",
				ConnReadPreference:     "secondaryPreferred",
				Address: "mongodb://fake-user@h1:1,h2:2/?authSource=admin&" +
					"replicaSet=rs0&tls=true&readPreference=secondaryPreferred",
			},
		},
		{
			name: "uri without read preference",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/"}),
			}},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://h:1/",
				Original:            "mongodb://h:1/",
				Hosts:               []string{"h:1"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				ConnReadPreference:  "secondary",
				Address:             "mongodb://h:1/?readPreference=secondary",
			},
		},
		{
			name: "uri with tags and staleness",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?readPreferenceTags=" +
					"dc:east&maxStalenessSeconds=120"}),
			}},
			want: builtView{
				AppName: mongoconn.AppName,
				ConnectionString: "mongodb://h:1/?readPreferenceTags=dc:east&" +
					"maxStalenessSeconds=120",
				Original: "mongodb://h:1/?readPreferenceTags=dc:east&" +
					"maxStalenessSeconds=120",
				Hosts:               []string{"h:1"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				ConnReadPreference:  "secondary",
				Address:             "mongodb://h:1/?readPreference=secondary",
			},
		},
		{
			name: "uri with read preference in capitals",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?readPreference=" +
					"SECONDARYPREFERRED"}),
			}},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://h:1/?readPreference=SECONDARYPREFERRED",
				Original:            "mongodb://h:1/?readPreference=SECONDARYPREFERRED",
				Hosts:               []string{"h:1"},
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondaryPreferred",
				Through:             "direct",
				ReadPreference:      "secondaryPreferred",
				ConnReadPreference:  "secondaryPreferred",
				Address:             "mongodb://h:1/?readPreference=secondaryPreferred",
			},
		},
		{
			name: "uri with direct connection",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?replicaSet=rs0&" +
					"directConnection=true"}),
			}},
			want: builtView{
				AppName:             mongoconn.AppName,
				ConnectionString:    "mongodb://h:1/?replicaSet=rs0&directConnection=true",
				Original:            "mongodb://h:1/?replicaSet=rs0&directConnection=true",
				Hosts:               []string{"h:1"},
				ReplicaSetName:      "rs0",
				Direct:              true,
				Timeout:             3,
				TCPKeepAliveSeconds: 30,
				Compressors:         "none",
				Mode:                "secondary",
				Through:             "direct",
				ReadPreference:      "secondary",
				ConnReadPreference:  "secondary",
				Address:             "mongodb://h:1/?replicaSet=rs0&readPreference=secondary",
			},
		},
		{
			name: "uri with GSSAPI",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-password@h:1/?authMechanism=GSSAPI&authMechanismProperties=SERVICE_NAME:" +
					"mongo-svc"}),
			}},
			wantErr: "uri authMechanism GSSAPI is not supported",
		},
		{
			name: "uri with lower case mechanism",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?" +
					"authMechanism=mongodb-aws"}),
			}},
			wantErr: "uri is not a valid MongoDB connection string",
		},
		{
			name: "uri with a hash after the key password",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?" +
					"tlsCertificateKeyFilePassword=fake#tail"}),
			}},
			wantErr: "uri is not a valid MongoDB connection string",
		},
		{
			name: "uri with a question mark in the user info",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake?pw@h:1/"}),
			}},
			wantErr: "uri is not a valid MongoDB connection string",
		},
		{
			name: "uri srv with GSSAPI before the lookup",
			c:    mongoconn.Config{URI: "test:uri", Through: ptr("direct")},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb+srv://" +
					"cluster.example.invalid/?authMechanism=GSSAPI"}),
			}},
			wantErr: "uri authMechanism GSSAPI is not supported",
		},
		{
			name: "uri srv lookup failed",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb+srv://" +
					"cluster.example.invalid/"}),
			}},
			wantErr: "uri mongodb+srv lookup failed",
		},
		{
			name:    "unknown kind",
			c:       mongoconn.Config{},
			args:    args{kind: "docker"},
			wantErr: "transport kind must be local or ssh",
		},
		{
			name:    "password without secrets",
			c:       mongoconn.Config{User: ptr("backup"), Password: "test:password"},
			args:    args{kind: "local"},
			wantErr: "secret resolver is required for password and uri",
		},
		{
			name:    "uri without secrets",
			c:       mongoconn.Config{URI: "test:uri"},
			args:    args{kind: "local"},
			wantErr: "secret resolver is required for password and uri",
		},
		{
			name: "password without reference",
			c:    mongoconn.Config{User: ptr("backup"), Password: "test:password"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{}),
			}},
			wantErr: "resolve password: " + errUnknownReference.Error(),
		},
		{
			name: "uri without reference",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{}),
			}},
			wantErr: "resolve uri: " + errUnknownReference.Error(),
		},
		{
			name: "uri with http scheme",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "http://h:1/"}),
			}},
			wantErr: "uri must start with mongodb:// or mongodb+srv://",
		},
		{
			name: "uri srv with ssh",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "ssh", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb+srv://" +
					"cluster.example.invalid/"}),
			}},
			wantErr: "mongodb+srv is not supported through tunnel",
		},
		{
			name: "uri srv with tunnel",
			c:    mongoconn.Config{URI: "test:uri", Through: ptr("tunnel")},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb+srv://" +
					"cluster.example.invalid/"}),
			}},
			wantErr: "mongodb+srv is not supported through tunnel",
		},
		{
			name: "uri not parsable",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:99999/"}),
			}},
			wantErr: "uri is not a valid MongoDB connection string",
		},
		{
			name: "uri user without password",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user@h:1/"}),
			}},
			wantErr: "uri has a user without password",
		},
		{
			name: "uri user without password scram",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user@h:1/?" +
					"authMechanism=SCRAM-SHA-256"}),
			}},
			wantErr: "uri has a user without password",
		},
		{
			name: "uri parameter name with percent",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?%74ls=true"}),
			}},
			wantErr: "uri is not a valid MongoDB connection string",
		},
		{
			name: "uri with unknown read preference",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?readPreference=bogus"}),
			}},
			wantErr: "uri has an invalid read preference",
		},
		{
			name: "uri with primary with tags",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?readPreference=" +
					"primary&readPreferenceTags=dc:east"}),
			}},
			wantErr: "uri has an invalid read preference",
		},
		{
			name: "uri with primary with staleness zero",
			c:    mongoconn.Config{URI: "test:uri"},
			args: args{kind: "local", opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?readPreference=" +
					"primary&maxStalenessSeconds=0"}),
			}},
			wantErr: "uri has an invalid read preference",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.Build(context.Background(), tt.args.kind, tt.args.opts...)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("Config.Build() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Config.Build() error = %v", err)
			}
			if got := view(got); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Config.Build() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestConfig_Build_gomaxprocs(t *testing.T) {
	// options.New of mongo-tools would set GOMAXPROCS to the number of CPUs.
	want := runtime.NumCPU() + 1
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(want))
	tests := []struct {
		name string
		c    mongoconn.Config
		opts []mongoconn.Option
	}{
		{
			name: "fields with password",
			c:    mongoconn.Config{User: ptr("backup"), Password: "test:password"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:password": "fake-password"}),
			},
		},
		{
			name: "uri",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-password@h:1/?tls=true"}),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.c.Build(context.Background(), "local", tt.opts...)
			if err != nil {
				t.Fatalf("Config.Build() error = %v", err)
			}
			if got := runtime.GOMAXPROCS(0); got != want {
				t.Errorf("GOMAXPROCS after Config.Build() = %d, want %d", got, want)
			}
		})
	}
}

func TestConfig_Build_secrets(t *testing.T) {
	tests := []struct {
		name    string
		c       mongoconn.Config
		opts    []mongoconn.Option
		fakes   []string
		wantErr bool
		// check tests the parts of a successful Build that must hold the fakes.
		check func(t *testing.T, b *mongoconn.Built)
	}{
		{
			name: "fields with password",
			c:    mongoconn.Config{User: ptr("backup"), Password: "test:password"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:password": "fake-password"}),
			},
			fakes: []string{"fake-password"},
			check: func(t *testing.T, b *mongoconn.Built) {
				if got := b.Tool.Password; got != "fake-password" {
					t.Errorf("Tool.Auth.Password = %q, want fake-password", got)
				}
				cs := b.Tool.ConnString
				if cs.Username != "" || cs.Password != "" {
					t.Errorf("ConnString user = %q, password = %q, want none",
						cs.Username, cs.Password)
				}
			},
		},
		{
			name: "uri with secret parameters",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-uri-password@h:1/?tls=true&tlsCertificateKeyFile=/etc/ssl/client.pem" +
					"&tlsCertificateKeyFilePassword=fake-key-password" +
					"&authMechanism=MONGODB-AWS" +
					"&authMechanismProperties=AWS_SESSION_TOKEN:fake-session-token"}),
			},
			fakes: []string{"fake-uri-password"},
			check: func(t *testing.T, b *mongoconn.Built) {
				cs := b.Tool.ConnString
				if got := b.Tool.Password; got != "fake-uri-password" {
					t.Errorf("Tool.Password = %q, want fake-uri-password", got)
				}
				if cs.Username != "fake-user" || cs.Password != "fake-uri-password" {
					t.Errorf("ConnString user = %q, password = %q, want the fakes",
						cs.Username, cs.Password)
				}
				if got := cs.SSLClientCertificateKeyPassword(); got != "fake-key-password" {
					t.Errorf("SSLClientCertificateKeyPassword() = %q, want fake-key-password",
						got)
				}
				if got := cs.AuthMechanismProperties["AWS_SESSION_TOKEN"]; got !=
					"fake-session-token" {
					t.Errorf("AWS_SESSION_TOKEN = %q, want fake-session-token", got)
				}
				if strings.Contains(b.Address, "fake-key-password") ||
					strings.Contains(b.Address, "fake-session-token") {
					t.Errorf("Address %q holds a secret parameter", b.Address)
				}
			},
		},
		{
			name: "uri with user info only",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-uri-password@h:1/"}),
			},
			fakes: []string{"fake-uri-password"},
			check: func(t *testing.T, b *mongoconn.Built) {
				cs := b.Tool.ConnString
				if got := b.Tool.Password; got != "fake-uri-password" {
					t.Errorf("Tool.Password = %q, want fake-uri-password", got)
				}
				if cs.Username != "" || cs.Password != "" {
					t.Errorf("ConnString user = %q, password = %q, want none",
						cs.Username, cs.Password)
				}
			},
		},
		{
			name: "uri with a hash after the key password",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/?tls=true&" +
					"tlsCertificateKeyFile=/etc/ssl/client.pem&" +
					"tlsCertificateKeyFilePassword=fake-key#fake-tail"}),
			},
			fakes:   []string{"fake-key", "fake-tail"},
			wantErr: true,
		},
		{
			name: "uri with a question mark in the user info",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake?pw@h:1/"}),
			},
			fakes:   []string{"fake-user", "fake?pw", "fake"},
			wantErr: true,
		},
		{
			name: "uri with a parameter name with U+0130",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-password@h:1/?authMechanism=MONGODB-AWS&" +
					"authMechan\u0130smProperties=AWS_SESSION_TOKEN:fake-session-token"}),
			},
			fakes:   []string{"fake-session-token", "fake-password"},
			wantErr: true,
		},
		{
			name: "uri with a broken password escape",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://fake-user:" +
					"fake-pw%zz@h:1/"}),
			},
			fakes:   []string{"fake-pw"},
			wantErr: true,
		},
		{
			name: "uri with a broken escape in the key password",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/" +
					"?tlsCertificateKeyFilePassword=%zzfake-key"}),
			},
			fakes:   []string{"fake-key"},
			wantErr: true,
		},
		{
			name: "uri with an escaped name of the key password",
			c:    mongoconn.Config{URI: "test:uri"},
			opts: []mongoconn.Option{
				mongoconn.WithSecrets(mapResolver{"test:uri": "mongodb://h:1/" +
					"?%74lsCertificateKeyFilePassword=fake-key-password"}),
			},
			fakes:   []string{"fake-key-password"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.c.Build(context.Background(), "local", tt.opts...)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Config.Build() error = %v, wantErr %v", err, tt.wantErr)
			}
			var texts []string
			if err != nil {
				texts = append(texts, err.Error())
			} else {
				texts = append(texts, got.Tool.ConnectionString,
					got.Tool.ConnString.Original, got.Address)
				tt.check(t, got)
			}
			for _, text := range texts {
				for _, fake := range tt.fakes {
					if strings.Contains(text, fake) {
						t.Errorf("%q holds %q", text, fake)
					}
				}
			}
		})
	}
}
